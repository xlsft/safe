package engine

import (
	"strings"
	"testing"

	"github.com/xlsft/safe/config"
)

func TestRestoreOutsideLiveSelection(t *testing.T) {
	f := newArchive(t)
	ctx, c := t.Context(), f.Config()
	snap, e := f.Run(ctx, "files")
	must(t, e)
	bucket := c.Sources["files"].S3.Bucket
	other := c.Sources["files"]
	other.S3 = &config.S3{
		Profile: "reader", Bucket: bucket, Prefix: "app/",
		Include: []string{"docs/shared/", "media/", "hidden/child/"},
		Exclude: []string{"media/tmp/", "hidden/"},
	}
	c.Sources["other"] = other
	restore := func(prefix string) error {
		return f.Restore(ctx, "archive", snap.ID, "s3://"+bucket+"/"+prefix)
	}
	for _, prefix := range []string{"files/new/", "app/", "app/docs/", "app/docs/shared/", "app/media/new/"} {
		if e := restore(prefix); e == nil || !strings.Contains(e.Error(), "overlaps source") {
			t.Fatalf("restore into %q: %v", prefix, e)
		}
	}
	for _, prefix := range []string{"files-copy/", "app/docs/private/", "app/media/tmp/", "app/hidden/"} {
		must(t, restore(prefix))
	}
	reject(t, restore("files-copy/"))
}
