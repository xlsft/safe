package engine

import (
	"testing"
	"time"
)

func TestManualReceiptKeepsLatestCoverage(t *testing.T) {
	c := senderSchedule(t, "1h")
	now := time.Now()
	newer := now.Add(-time.Minute)
	hold := now.Add(-2 * time.Minute)
	recordManualReceipt(c, "system", newer, hold)
	recordManualReceipt(c, "system", now, hold.Add(-time.Hour))
	if completed, covered, ok := readManual(c, "system"); !ok || !completed.Equal(newer) || !covered.Equal(hold) {
		t.Fatal(completed, covered, ok)
	}
	recordManual(c, "system", newer.Add(-time.Second))
	if completed, covered, ok := readManual(c, "system"); !ok || !completed.Equal(covered) || !covered.Equal(newer.Add(-time.Second)) {
		t.Fatal(completed, covered, ok)
	}
}
