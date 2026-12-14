package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"hash"
	"os"
	"runtime"
)

type verityInfo struct {
	hashData, hashTree imageExtent
	fecData, fec       imageExtent
	algorithm          string
	salt               []byte
	roots              uint64
}

func (v verityInfo) hasher() (hash.Hash, error) {
	switch v.algorithm {
	case "sha1":
		return sha1.New(), nil
	case "sha256":
		return sha256.New(), nil
	case "sha512":
		return sha512.New(), nil
	default:
		return nil, fmt.Errorf("Thuật toán cây verity %q chưa được hỗ trợ", v.algorithm)
	}
}

func treeLevels(block, inputBlocks, stride uint64) []uint64 {
	var sizes []uint64
	for inputBlocks > 1 {
		inputBlocks = (inputBlocks*stride + block - 1) / block
		sizes = append(sizes, inputBlocks)
	}
	return sizes
}

func (v verityInfo) validate(block, length uint64) error {
	maxBlocks := length / block
	for _, pair := range [][2]imageExtent{{v.hashData, v.hashTree}, {v.fecData, v.fec}} {
		data, generated := pair[0], pair[1]
		if generated.count == 0 {
			continue
		}
		if data.count == 0 || data.start >= maxBlocks || data.count > maxBlocks-data.start ||
			generated.start < data.start+data.count || generated.start >= maxBlocks ||
			generated.count > maxBlocks-generated.start {
			return errors.New("Extent verity/FEC nằm ngoài ảnh hoặc chồng lấn")
		}
	}
	if v.hashTree.count > 0 {
		h, err := v.hasher()
		if err != nil {
			return err
		}
		var count uint64
		for _, n := range treeLevels(block, v.hashData.count, digestStride(h.Size())) {
			count += n
		}
		if count != v.hashTree.count {
			return errors.New("Số block của cây verity khác manifest")
		}
	}
	if v.fec.count > 0 {
		if v.roots == 0 || v.roots >= 255 {
			return errors.New("Số parity FEC không hợp lệ")
		}
		dataPerRound := 255 - v.roots
		rounds := (v.fecData.count + dataPerRound - 1) / dataPerRound
		if rounds*v.roots != v.fec.count {
			return errors.New("Số block FEC khác manifest")
		}
	}
	return nil
}

func digestStride(size int) uint64 {
	stride := 1
	for stride < size {
		stride <<= 1
	}
	return uint64(stride)
}

func (v verityInfo) generate(file *os.File, block uint64) error {
	if v.hashTree.count > 0 {
		if err := v.writeHashTree(file, block); err != nil {
			return fmt.Errorf("Cây verity: %w", err)
		}
	}
	if v.fec.count > 0 {
		if err := v.writeFEC(file, block); err != nil {
			return fmt.Errorf("FEC: %w", err)
		}
	}
	return nil
}

func (v verityInfo) writeHashTree(file *os.File, block uint64) error {
	h, err := v.hasher()
	if err != nil {
		return err
	}
	stride := digestStride(h.Size())
	levels := treeLevels(block, v.hashData.count, stride)
	meter := newByteProgress("Dựng lại cây verity", int64(v.hashTree.count*block))
	readBlock, hashBlock := make([]byte, block), make([]byte, block)
	from, fromCount := v.hashData.start, v.hashData.count
	end := v.hashTree.start + v.hashTree.count
	perBlock := block / stride
	for _, level := range levels {
		end -= level
		for j := uint64(0); j < level; j++ {
			clear(hashBlock)
			for i := uint64(0); i < perBlock && j*perBlock+i < fromCount; i++ {
				index := from + j*perBlock + i
				if _, err := file.ReadAt(readBlock, int64(index*block)); err != nil {
					return err
				}
				h.Reset()
				_, _ = h.Write(v.salt)
				_, _ = h.Write(readBlock)
				h.Sum(hashBlock[i*stride : i*stride])
			}
			if _, err := file.WriteAt(hashBlock, int64((end+j)*block)); err != nil {
				return err
			}
			meter.add(int64(block))
		}
		from, fromCount = end, level
	}
	return nil
}

// Android uses RS(255, 255-roots) over GF(2^8), with primitive polynomial 0x11d.
func fecProducts(roots int) [][256]byte {
	var exp [510]byte
	var log [256]int
	value := 1
	for power := 0; power < 255; power++ {
		exp[power], exp[power+255] = byte(value), byte(value)
		log[value] = power
		value <<= 1
		if value >= 256 {
			value ^= 0x11d
		}
	}
	generator := make([]byte, roots+1)
	generator[0] = 1
	for root := 0; root < roots; root++ {
		generator[root+1] = 1
		for i := root; i > 0; i-- {
			coefficient := generator[i]
			generator[i] = generator[i-1]
			if coefficient != 0 {
				generator[i] ^= exp[log[coefficient]+root]
			}
		}
		generator[0] = exp[log[generator[0]]+root]
	}
	products := make([][256]byte, roots)
	for i := range products {
		coefficient := generator[roots-1-i]
		if coefficient != 0 {
			for f := 1; f < 256; f++ {
				products[i][f] = exp[log[coefficient]+log[f]]
			}
		}
	}
	return products
}

func (v verityInfo) writeFEC(file *os.File, block uint64) error {
	roots := int(v.roots)
	dataPerRound := 255 - v.roots
	rounds := (v.fecData.count + dataPerRound - 1) / dataPerRound
	products := fecProducts(roots)
	meter := newByteProgress("Dựng lại dữ liệu kiểm lỗi FEC", int64(v.fec.count*block))
	return runOperations(0, int(rounds), min(runtime.GOMAXPROCS(0), 3), func(index int) error {
		round := uint64(index)
		data, parity := make([]byte, block), make([]byte, block*v.roots)
		for column := uint64(0); column < dataPerRound; column++ {
			source := round + column*rounds
			if source < v.fecData.count {
				if _, err := file.ReadAt(data, int64((v.fecData.start+source)*block)); err != nil {
					return err
				}
			} else {
				clear(data)
			}
			updateParity(data, parity, products)
		}
		if _, err := file.WriteAt(parity, int64((v.fec.start+round*v.roots)*block)); err != nil {
			return err
		}
		meter.add(int64(len(parity)))
		return nil
	})
}

func updateParity(data, parity []byte, products [][256]byte) {
	roots := len(products)
	if roots == 2 {
		first, second := &products[0], &products[1]
		for i, value := range data {
			p := parity[2*i : 2*i+2]
			feedback := p[0] ^ value
			p[0], p[1] = p[1]^first[feedback], second[feedback]
		}
		return
	}
	for i, value := range data {
		p := parity[i*roots : (i+1)*roots]
		feedback := p[0] ^ value
		for j := 0; j < roots-1; j++ {
			p[j] = p[j+1] ^ products[j][feedback]
		}
		p[roots-1] = products[roots-1][feedback]
	}
}
