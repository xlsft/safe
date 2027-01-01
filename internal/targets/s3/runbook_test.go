package s3

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/xlsft/safe/internal/transport/s3client"
)

func TestRunbookMultipartLimits(t *testing.T) {
	data, err := os.ReadFile("../../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(data), ",", "")
	want := fmt.Sprintf("%d parts of up to %d GiB", s3client.MaxParts, s3client.MaxObjectSize/s3client.MaxParts>>30)
	if !strings.Contains(text, want) || strings.Contains(text, "10000 parts of 8 MiB") {
		t.Fatalf("runbook should describe adaptive size limit: %s", want)
	}
}
