package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWalk(t *testing.T) {
	fsys := fstest.MapFS{
		"p/a.go":              {Data: []byte("package a")},
		"p/sub/b.go":          {Data: []byte("package b")},
		"p/.env":              {Data: []byte("KEY=1")},
		"p/.hidden/c.go":      {Data: []byte("x")},
		"p/node_modules/m.js": {Data: []byte("x")},
		"p/id_rsa":            {Data: []byte("x")},
		"p/notes.md":          {Data: []byte("# n")},
	}
	ctx := context.Background()
	got, err := Walk(ctx, fsys, "p")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"p/a.go", "p/notes.md", "p/sub/b.go"}
	if !slices.Equal(got, want) {
		t.Fatalf("dir: %v", got)
	}
	if got, _ = Walk(ctx, fsys, "p/*"); !slices.Equal(got, want) {
		t.Fatalf("glob: %v", got)
	}
	if got, _ = Walk(ctx, fsys, "p/*.go"); !slices.Equal(got, []string{"p/a.go"}) {
		t.Fatalf("glob go: %v", got)
	}
	// Named on its own, a file is taken as it is.
	if got, _ = Walk(ctx, fsys, "p/.env"); !slices.Equal(got, []string{"p/.env"}) {
		t.Fatalf("explicit: %v", got)
	}
	if _, err := Walk(ctx, fsys, "p/*.rs"); err == nil {
		t.Fatal("empty glob taken")
	}
}

func TestText(t *testing.T) {
	ctx := context.Background()
	if s, err := Text(ctx, "a.txt", []byte("zażółć")); err != nil || s != "zażółć" {
		t.Fatal(s, err)
	}
	if _, err := Text(ctx, "a.bin", []byte{0, 1, 2}); !errors.Is(err, ErrBinary) {
		t.Fatal(err)
	}
	if tool, ok := Document("X.PDF"); !ok || tool != "pdftotext" {
		t.Fatal(tool, ok)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.md", []byte("alpha"))
	write("d/b.txt", []byte("beta"))
	write("d/img.png", []byte{0x89, 'P', 'N', 'G', 0})
	write("d/.env", []byte("SECRET=1"))
	ctx := context.Background()
	got, skipped, err := Load(ctx, []string{filepath.Join(dir, "a.md"), filepath.Join(dir, "d"), "-"}, strings.NewReader("from stdin"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range got {
		names = append(names, filepath.Base(f.Name))
	}
	if !slices.Equal(names, []string{"a.md", "b.txt", "stdin"}) || got[2].Text != "from stdin" {
		t.Fatalf("%v", got)
	}
	if len(skipped) != 1 || !strings.HasSuffix(skipped[0], "img.png") {
		t.Fatalf("skipped %v", skipped)
	}
	// A binary named on its own is an error.
	if _, _, err := Load(ctx, []string{filepath.Join(dir, "d/img.png")}, nil); err == nil {
		t.Fatal("binary taken")
	}
}

func TestConvert(t *testing.T) {
	if _, err := exec.LookPath("pandoc"); err != nil {
		t.Skip("no pandoc")
	}
	ctx := context.Background()
	cmd := exec.Command("pandoc", "-f", "markdown", "-t", "docx", "-o", "-")
	cmd.Stdin = strings.NewReader("# Title\n\nSome **text** here.\n")
	var docx bytes.Buffer
	cmd.Stdout = &docx
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	text, err := Text(ctx, "doc.docx", docx.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "Title") || !strings.Contains(text, "text") {
		t.Fatalf("%q", text)
	}
}

// minimalPDF is a one-page PDF that shows text.
func minimalPDF(text string) []byte {
	stream := "BT /F1 24 Tf 72 700 Td (" + text + ") Tj ET"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}

func TestPDF(t *testing.T) {
	if _, err := exec.LookPath("pdftotext"); err != nil {
		t.Skip("no pdftotext")
	}
	ctx := context.Background()
	text, err := Text(ctx, "doc.PDF", minimalPDF("Hello from a PDF"))
	if err != nil || !strings.Contains(text, "Hello from a PDF") {
		t.Fatalf("%q %v", text, err)
	}
	if _, err := Text(ctx, "broken.pdf", []byte("not a pdf")); err == nil {
		t.Fatal("a broken PDF gave text")
	}
}
