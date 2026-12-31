package engine

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

func TestObjectArchiveAndRestoreBoundaries(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	src := c.Sources["files"].S3
	src.Credentials.File = f.dir + "/absent"
	_, e := f.Run(ctx, "files")
	reject(t, e)
	src.Credentials.File = ""
	f.deny("GET", "files/")
	_, e = f.Run(ctx, "files")
	reject(t, e)
	f.fault.Store(nil)
	snap, e := f.Run(ctx, "files")
	must(t, e)
	for _, dest := range []string{t.TempDir(), "s3://", "s3://bucket/key", "s3://" + src.Bucket + "/backup/", "s3://" + src.Bucket + "/files/"} {
		reject(t, f.Restore(ctx, "archive", "files@latest", dest))
	}
	for _, ref := range []string{"web@", "other@latest", "missing"} {
		_, _, e = f.Lookup(ctx, "archive", ref)
		reject(t, e)
		reject(t, f.Restore(ctx, "archive", ref, t.TempDir()))
	}
	reject(t, f.Restore(ctx, "absent", snap.ID, t.TempDir()))
	for _, q := range [][2]string{{"bad", ""}, {"other@latest", ""}, {"files@latest", "/../item"}, {"web@latest", ""}, {"files@latest", "/absent"}} {
		_, e := f.Export(ctx, q[0], q[1])
		reject(t, e)
	}
	x, e := f.Export(ctx, "files@latest", "")
	must(t, e)
	defer x.Close()
	reject(t, x.WriteRange(ctx, io.Discard, 0, x.Size+1))
	reader, writer := io.Pipe()
	must(t, reader.Close())
	defer writer.Close()
	for _, start := range []int64{0, 512} {
		if e = x.WriteRange(ctx, writer, start, 1); !errors.Is(e, io.ErrClosedPipe) {
			t.Fatal(e)
		}
	}
	var buf bytes.Buffer
	must(t, x.WriteRange(ctx, &buf, 0, x.Size))
	tr := tar.NewReader(&buf)
	for _, ext := range []string{"json", "bin"} {
		h, e := tr.Next()
		must(t, e)
		if h.Name != "objects/000000000001."+ext {
			t.Fatal(h.Name)
		}
		data, e := io.ReadAll(tr)
		must(t, e)
		if ext == "bin" && string(data) != "abc" {
			t.Fatal("incorrect object")
		}
	}
	if _, e = tr.Next(); e != io.EOF {
		t.Fatal("unexpected archive entries")
	}
}

func TestRejectUnsafeTarPath(t *testing.T) {
	f := newArchive(t)
	must(t, os.WriteFile(f.dir+"/tree/a:b", []byte("test"), 0600))
	_, e := f.Run(t.Context(), "web")
	must(t, e)
	if _, e = f.Export(t.Context(), "web@latest", ""); e == nil || !strings.Contains(e.Error(), "unsafe archive path") {
		t.Fatal(e)
	}
}

func TestExportChecksSelectedPayloads(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	must(t, os.WriteFile(f.dir+"/tree/empty", nil, 0600))
	for _, source := range []string{"web", "files"} {
		_, e := f.Run(ctx, source)
		must(t, e)
	}

	x, e := f.Export(ctx, "files@latest", "")
	must(t, e)
	f.deny("GET", "/blocks/")
	// Losing a block after preparation must also interrupt the transfer.
	reject(t, x.WriteRange(ctx, io.Discard, 0, x.Size))
	x.Close()
	for _, ref := range []string{"web@latest", "files@latest"} {
		if x, e := f.Export(ctx, ref, ""); e == nil {
			x.Close()
			t.Fatalf("%s: prepared export with an unreadable block", ref)
		}
	}
	// Unavailable siblings must not prevent a scoped export.
	x, e = f.Export(ctx, "web@latest", "/empty")
	must(t, e)
	x.Close()
}

func TestExportReportsOnlySelectedOmissions(t *testing.T) {
	f := newArchive(t)
	ctx := t.Context()
	tree := f.dir + "/tree"
	must(t, os.Mkdir(tree+"/docs", 0700))
	must(t, os.WriteFile(tree+"/docs/file", []byte("selected"), 0600))
	must(t, os.Link(tree+"/docs/file", tree+"/docs/hard"))
	must(t, os.Symlink("../item", tree+"/docs/link"))
	must(t, os.Symlink("item", tree+"/outside"))
	_, e := f.Run(ctx, "web")
	must(t, e)

	x, e := f.Export(ctx, "web@latest", "/docs")
	must(t, e)
	defer x.Close()
	want := Omissions{Symlinks: 1, Hardlinks: 1}
	reject(t, x.WriteRange(ctx, nil, 0, x.Size))
	if x.Omitted != want {
		t.Fatalf("omissions: got %+v, want %+v", x.Omitted, want)
	}
	var buf bytes.Buffer
	must(t, x.WriteRange(ctx, &buf, 0, x.Size))
	tr := tar.NewReader(&buf)
	header, e := tr.Next()
	must(t, e)
	if header.Name != "docs/file" {
		t.Fatal(header.Name)
	}
	if _, e = tr.Next(); e != io.EOF || x.Omitted != want {
		t.Fatalf("unexpected entry or changed counts after streaming: %v, %+v", e, x.Omitted)
	}
}
