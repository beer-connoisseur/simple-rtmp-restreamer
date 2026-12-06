package quality

import (
	"bytes"
	"fmt"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFreezeDetection(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("requires ffmpeg")
	}
	// A short pause, motion, a long freeze on a non-black frame, then motion.
	const video = "testsrc2=s=160x90:r=8:d=3,tpad=stop_mode=clone:stop_duration=5[a];" +
		"testsrc2=s=160x90:r=8:d=3,tpad=stop_mode=clone:stop_duration=34[b];" +
		"testsrc2=s=160x90:r=8:d=3[c];[a][b][c]concat=n=3:v=1:a=0"
	// Compression across successive GOPs can slightly change a still picture.
	input := filepath.Join(t.TempDir(), "lecture.mkv")
	encode := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-f", "lavfi", "-i", video,
		"-c:v", "libx265", "-threads", "1", "-g", "16", "-bf", "0", "-preset", "ultrafast",
		"-tune", "zerolatency", "-x265-params", "pools=1:log-level=error", input)
	if msg, encodeErr := encode.CombinedOutput(); encodeErr != nil {
		t.Fatalf("encode H.265: %v: %s", encodeErr, msg)
	}
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-v", "error", "-i", input,
		"-vf", videoQualityFilter, "-f", "null", "-")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	watchdog := time.NewTimer(time.Hour)
	defer watchdog.Stop()
	var states []float64
	err = readVideoQuality(bytes.NewReader(out), func(black float64) {
		if black != 0 {
			t.Errorf("unexpected black screen in test pattern")
		}
	}, func(v float64) { states = append(states, v) }, slog.Default(), watchdog)
	if err != nil || !slices.Equal(states, []float64{0, 1, 0}) {
		t.Fatalf("freeze transitions %v, error %v", states, err)
	}
}

func TestFreezeConfirmationAcrossTimestampGap(t *testing.T) {
	t.Parallel()
	var data strings.Builder
	for i := range 36 {
		second := i
		if i >= 2 {
			second += 60
		}
		fmt.Fprintf(&data, "frame:%d pts_time:%d\n", i, second)
		if i == 2 {
			data.WriteString("lavfi.freezedetect.freeze_start=0\n")
		}
		if i == 34 {
			data.WriteString("lavfi.freezedetect.freeze_end=94\n")
		}
		data.WriteString("lavfi.blackframe.pblack=0\n")
	}
	watchdog := time.NewTimer(time.Hour)
	defer watchdog.Stop()
	var state float64
	var samples []float64
	err := readVideoQuality(strings.NewReader(data.String()), func(float64) {
		samples = append(samples, state)
	}, func(v float64) { state = v }, slog.Default(), watchdog)
	if err != nil || len(samples) != 36 {
		t.Fatalf("samples %d, error %v", len(samples), err)
	}
	// The jump at frame 2 cannot confirm a freeze. Only 30 seconds of
	// subsequent samples can, and motion at frame 34 clears it.
	if samples[31] != 0 || samples[33] != 1 || samples[34] != 0 {
		t.Fatalf("freeze history %v", samples)
	}
}
