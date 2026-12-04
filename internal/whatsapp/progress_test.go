package whatsapp

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestProgressFileCountsWritesNotWriteAt(t *testing.T) {
	tmp, err := os.Create(filepath.Join(t.TempDir(), "dl"))
	if err != nil {
		t.Fatal(err)
	}
	defer tmp.Close()
	var got []int
	f := &progressFile{File: tmp, total: 1000, last: -1, report: func(p int) { got = append(got, p) }}
	// io.Copy as whatsmeow does it: through ReadFrom, which must still count
	if _, err := io.Copy(f, io.LimitReader(bytes.NewReader(make([]byte, 1026)), 1026)); err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[len(got)-1] != 99 || !slices.IsSorted(got) {
		t.Fatalf("reports %v, want rising to 99", got)
	}
	n := len(got)
	if _, err := f.WriteAt(make([]byte, 500), 0); err != nil { // decrypting in place
		t.Fatal(err)
	}
	if len(got) != n {
		t.Errorf("WriteAt reported %v", got[n:])
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil { // a retry
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	if got[len(got)-1] != 10 {
		t.Errorf("after a retry wrote 100 of 1000: %d%%, want 10%%", got[len(got)-1])
	}
}
