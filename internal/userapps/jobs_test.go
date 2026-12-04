package userapps

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
)

// A job's stdout is kept up to its limit; past it the job fails and is
// stopped, whatever writes into its pipe.
func TestCappedBuffer(t *testing.T) {
	stopped := 0
	c := &cappedBuffer{stop: func() { stopped++ }}
	if _, err := c.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	big := make([]byte, maxJobOutput)
	if _, err := c.Write(big); !errors.Is(err, errJobOutput) || !c.over || stopped != 1 {
		t.Fatalf("past the limit: %v, over %v, stopped %d", err, c.over, stopped)
	}
	if _, err := c.Write([]byte("x")); err == nil || stopped != 1 || c.b.Len() != 3 {
		t.Fatalf("after the limit: %v, stopped %d, kept %d", err, stopped, c.b.Len())
	}
}

// Progress lines go to progress; the others to the log, at most
// maxJobLogLines of them.
func TestLogStderr(t *testing.T) {
	var logged bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logged)
	in := strings.Repeat("noise\n", 3*maxJobLogLines) + `{"bytes":1}` + "\n"
	var progress int
	logStderr(strings.NewReader(in), "scan", func([]byte) { progress++ })
	if n := strings.Count(logged.String(), "noise"); n != maxJobLogLines {
		t.Errorf("logged %d lines", n)
	}
	if !strings.Contains(logged.String(), "further output dropped") || progress != 1 {
		t.Errorf("progress %d, log %q", progress, logged.String()[len(logged.String())-80:])
	}
}
