package main

import (
	"archive/zip"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func apkFixture(t *testing.T, filename, manifest string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "apk", manifest+".axml"))
	if err != nil {
		t.Fatal(err)
	}
	var result bytes.Buffer
	z := zip.NewWriter(&result)
	member, err := z.Create("AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filename), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, result.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	return result.Bytes()
}

func TestAPKScanIncludesDelApp(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"app/One/base.apk", "priv-app/Two/split.apk", "system/cust/EUEX/del-app/Three/base.APK", "other/del-apps/not.apk"} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("fixture"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	list, targets, err := scanAPKs(root, "system")
	if err != nil {
		t.Fatal(err)
	}
	want := []apk{{"system", "app/One/base.apk"}, {"system", "priv-app/Two/split.apk"}, {"system", "system/cust/EUEX/del-app/Three/base.APK"}}
	destinations := []apk{{"system", "app"}, {"system", "priv-app"}, {"system", "system/cust/EUEX/del-app"}}
	if !reflect.DeepEqual(list, want) || !reflect.DeepEqual(targets, destinations) {
		t.Fatalf("scanned APKs %v and folders %v", list, targets)
	}
	rel := want[2].Path
	if !underApp(rel) || underApp("../del-app/a.apk") || underApp("del-apps/a.apk") {
		t.Fatal("invalid APK removal scope")
	}
	dst := t.TempDir()
	if err := copyTree(root, dst, map[string]bool{rel: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, rel)); !os.IsNotExist(err) {
		t.Fatalf("selected del-app APK was kept: %v", err)
	}
}

func TestAddStandaloneAPKWithOriginalAPKKept(t *testing.T) {
	src, dst, work := t.TempDir(), t.TempDir(), t.TempDir()
	folder := "system/app"
	if err := os.MkdirAll(filepath.Join(src, folder), 0755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(src, folder, "Original.apk")
	if err := os.WriteFile(old, []byte("original"), 0644); err != nil {
		t.Fatal(err)
	}
	const packageName = "vn.otaslot.fixture"
	const id = "0123456789abcdef0123456789abcdef"
	add := apkAddition{apk: apk{"system", folder}, ID: id, Package: packageName}
	data := apkFixture(t, filepath.Join(work, "added-apks", id+".apk"), "base")
	if err := saveJSON(filepath.Join(work, "apk-additions.json"), []apkAddition{add}); err != nil {
		t.Fatal(err)
	}
	added, packages, err := readAPKAdditions(work, map[string]int64{"system": 1})
	if err != nil || len(added["system"]) != 1 || !packages[packageName] {
		t.Fatalf("additions rejected: %v", err)
	}
	if err := copyTree(src, dst, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := addAPKToTree(src, dst, added["system"][0], nil); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(dst, folder, packageName, packageName+".apk")
	got, err := os.ReadFile(filename)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("wrong inserted APK: %v", err)
	}
	info, err := os.Stat(filename)
	if err != nil || info.Mode().Perm() != 0644 {
		t.Fatalf("invalid APK mode: %v", err)
	}
	if err := addAPKToTree(src, dst, added["system"][0], nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination accepted: %v", err)
	}
	original, err := os.ReadFile(filepath.Join(dst, folder, "Original.apk"))
	if err != nil || string(original) != "original" {
		t.Fatalf("original APK altered: %v", err)
	}
	entryInfo, err := os.Stat(filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAPKConflict(filename, folder+"/"+packageName+"/"+packageName+".apk", fs.FileInfoToDirEntry(entryInfo), packages); err == nil {
		t.Fatal("retained duplicate accepted")
	}
	apkFixture(t, filepath.Join(work, "added-apks", id+".apk"), "split")
	if _, err := checkedAPK(work, id, packageName); err == nil || !strings.Contains(err.Error(), "độc lập") {
		t.Fatalf("split APK not rejected: %v", err)
	}
}
