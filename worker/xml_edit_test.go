package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unicode/utf16"
)

func writeXMLFixture(t *testing.T, root, path string, content []byte) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, content, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestScanOnlyXMLInRequestedFolders(t *testing.T) {
	root := t.TempDir()
	items := []string{
		"etc/config/main.xml",
		"etc/config/nested/extra.XML",
		"system/etc/extension/features.xml",
	}
	for _, path := range append(append([]string(nil), items...),
		"etc/config/README.md", "etc/configuration/not-listed.xml", "etc/permissions/not-listed.xml",
		"etc/extension_backup/not-listed.xml", "my_etc/config/not-listed.xml") {
		writeXMLFixture(t, root, path, []byte("<item/>"))
	}
	if err := os.Symlink("main.xml", filepath.Join(root, "etc/config/symlink.xml")); err != nil {
		t.Fatal(err)
	}
	found, err := xmlFilesIn(root, "system")
	if err != nil {
		t.Fatal(err)
	}
	want := make([]xmlFile, 0, len(items))
	for _, path := range items {
		want = append(want, xmlFile{"system", path, 7})
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("found %+v, want %+v", found, want)
	}
	for _, path := range []string{"../etc/config/not-listed.xml", "/etc/config/not-listed.xml", "etc/extension/../config/a.xml"} {
		if editableXML(path) {
			t.Fatalf("accepted non-local or unclean path %q", path)
		}
	}
}

func TestApplySavedXMLAndAPKRemovalsTogether(t *testing.T) {
	source, destination, work := t.TempDir(), t.TempDir(), t.TempDir()
	path := "etc/config/main.xml"
	original, edited := append([]byte{0xef, 0xbb, 0xbf}, []byte("<a enabled=\"false\"/>")...), []byte("<a enabled=\"true\"/>")
	writeXMLFixture(t, source, path, original)
	writeXMLFixture(t, source, "app/Remove/Remove.apk", []byte("remove"))
	writeXMLFixture(t, source, "app/Keep/Keep.apk", []byte("keep"))
	if err := os.Chmod(filepath.Join(source, path), 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(source, path), filepath.Join(source, "etc/config/another.xml")); err != nil {
		t.Fatal(err)
	}
	writeXMLFixture(t, work, "xml-edits/system/"+path, edited)
	writeXMLFixture(t, work, "xml-edits/system/etc/config/.unused.tmp", nil)

	edits, err := readXMLChanges(work, map[string]int64{"system": 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := copyTree(source, destination, map[string]bool{"app/Remove/Remove.apk": true}, edits["system"], nil); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(destination, path))
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatalf("XML mode was not preserved: %v", err)
	}
	for _, check := range []struct {
		root, path string
		data       []byte
	}{
		{source, path, original},
		{destination, path, append([]byte{0xef, 0xbb, 0xbf}, edited...)},
		{destination, "etc/config/another.xml", original},
		{destination, "app/Keep/Keep.apk", []byte("keep")},
	} {
		data, err := os.ReadFile(filepath.Join(check.root, check.path))
		if err != nil || !bytes.Equal(data, check.data) {
			t.Fatalf("%s: got %q, want %q: %v", check.path, data, check.data, err)
		}
	}
	if _, err := os.Stat(filepath.Join(destination, "app/Remove/Remove.apk")); !os.IsNotExist(err) {
		t.Fatalf("selected APK still exists: %v", err)
	}
	edits["system"]["etc/extension/missing.xml"] = edits["system"][path]
	if err := copyTree(source, t.TempDir(), nil, edits["system"], nil); err == nil {
		t.Fatal("stale XML edit silently omitted")
	}
}

func TestXMLValidationAndUTF16RoundTrip(t *testing.T) {
	text := `<?xml version="1.0" encoding="UTF-16"?><t>Nội dung 🛠</t>`
	want := []byte{0xff, 0xfe}
	for _, unit := range utf16.Encode([]rune(text)) {
		want = binary.LittleEndian.AppendUint16(want, unit)
	}
	decoded, format, err := decodeXML(want)
	if err != nil || decoded != text {
		t.Fatalf("UTF-16 XML did not decode: %v", err)
	}
	encoded, err := format.encode(decoded)
	if err != nil || !bytes.Equal(encoded, want) {
		t.Fatalf("UTF-16 XML did not round-trip: %v", err)
	}
	for _, invalid := range []string{`<t><other></t>`, `<t/><second/>`, `<?xml version="1.0" encoding="UTF-8"?><t/>`} {
		if _, err := format.encode(invalid); err == nil {
			t.Fatalf("XML validation accepted %q", invalid)
		}
	}
	work := t.TempDir()
	writeXMLFixture(t, work, "xml-draft", []byte("<t><unclosed>"))
	if err := validateXMLDraft(work, "UTF-8"); err == nil {
		t.Fatal("accepted invalid draft")
	}
	writeXMLFixture(t, work, "xml-draft", []byte("<t><closed/></t>"))
	if err := validateXMLDraft(work, "UTF-8"); err != nil {
		t.Fatal(err)
	}
}
