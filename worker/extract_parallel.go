package main

import (
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
)

func extractOperations(payload io.ReaderAt, p payloadDescription, img imageDescription, base imageBase, out io.WriterAt, title string) error {
	var total int64
	for _, op := range img.operations {
		for _, extent := range op.extents {
			total += int64(min(extent.count*p.block, img.size-extent.start*p.block))
		}
	}
	meter := newByteProgress("Dựng ảnh · "+title, total)
	apply := func(index int) error {
		op := img.operations[index]
		if err := extractOperation(payload, p, img, op, base, out, meter); err != nil {
			return fmt.Errorf("Thao tác %d (%s): %w", index+1, operationNames[op.kind], err)
		}
		return nil
	}
	workers := min(runtime.GOMAXPROCS(0), 3)
	for start := 0; start < len(img.operations); {
		if img.operations[start].usesLargeBuffers() {
			if err := apply(start); err != nil {
				return err
			}
			start++
			continue
		}
		end := start + 1
		for end < len(img.operations) && !img.operations[end].usesLargeBuffers() {
			end++
		}
		if err := runOperations(start, end, workers, apply); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (op operation) usesLargeBuffers() bool {
	return op.kind == opPuffDiff || op.kind == opLZ4BSDiff || op.kind == opLZ4PuffDiff
}

func runOperations(start, end, workers int, apply func(int) error) error {
	workers = min(workers, end-start)
	if workers == 1 {
		for index := start; index < end; index++ {
			if err := apply(index); err != nil {
				return err
			}
		}
		return nil
	}
	var next atomic.Int64
	next.Store(int64(start))
	var failed atomic.Bool
	var first sync.Once
	var failure error
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for !failed.Load() {
				index := int(next.Add(1) - 1)
				if index >= end {
					return
				}
				if err := apply(index); err != nil {
					failed.Store(true)
					first.Do(func() { failure = err })
					return
				}
			}
		}()
	}
	group.Wait()
	return failure
}
