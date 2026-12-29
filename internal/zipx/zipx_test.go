package zipx

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteZipStoresPackedTypes(t *testing.T) {
	dir := t.TempDir()
	text := bytes.Repeat([]byte("satır\n"), 2000)
	for _, n := range []string{"a.txt", "b.JPG", "c.zip"} {
		if err := os.WriteFile(filepath.Join(dir, n), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(t.TempDir(), "x.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteZip(f, dir); err != nil {
		t.Fatal(err)
	}
	f.Close()
	zr, err := zip.OpenReader(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range zr.File {
		if want := map[string]uint16{"a.txt": zip.Deflate, "b.JPG": zip.Store, "c.zip": zip.Store}[m.Name]; m.Method != want {
			t.Errorf("%s: yöntem %d, %d olmalı", m.Name, m.Method, want)
		}
	}
	zr.Close()
	out := t.TempDir()
	if n, err := ExtractZip(p, out, false); err != nil || n != 3 {
		t.Fatalf("%d %v", n, err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "b.JPG")); !bytes.Equal(b, text) {
		t.Fatal("saklanan dosya bozuldu")
	}
}
