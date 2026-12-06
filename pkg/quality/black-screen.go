package quality

import (
	"bufio"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Inspect real frames at most twice a second. Normalize luma to full range,
// then count pixels below 10% brightness in the reduced picture
const blackScreenFilter = `select='isnan(prev_selected_t)+gte(abs(t-prev_selected_t),0.5)',` +
	`scale=160:90:flags=area:out_range=full,format=yuv420p,blackframe=amount=0:threshold=26,` +
	`metadata=mode=print:key=lavfi.blackframe.pblack:file='pipe\:1':direct=1`

func readBlackScreen(output io.Reader, setState func(float64), logger *slog.Logger, watchdog *time.Timer) error {
	const confirmSeconds = 5
	var timestamp, previous float64
	var confirmed bool
	start := -1.0
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		line := scanner.Text()
		if _, raw, ok := strings.Cut(line, "pts_time:"); ok {
			value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
			if err != nil {
				return err
			}
			timestamp = value
			continue
		}
		raw, ok := strings.CutPrefix(line, "lavfi.blackframe.pblack=")
		if !ok {
			continue
		}
		percent, err := strconv.Atoi(raw)
		if err != nil {
			return err
		}
		watchdog.Reset(decoderTimeout)
		if timestamp < previous || timestamp-previous >= decoderTimeout.Seconds() {
			start = -1
			confirmed = false
		}
		previous = timestamp
		switch {
		case percent < 98:
			if confirmed {
				logger.Info("video_black_screen_ended", "duration_seconds", timestamp-start)
			}
			start = -1
			confirmed = false
		case start < 0:
			start = timestamp
		case !confirmed && timestamp-start >= confirmSeconds:
			logger.Info("video_black_screen_started", "video_offset_seconds", start)
			confirmed = true
		}
		if confirmed {
			setState(1)
		} else {
			setState(0)
		}
	}
	return scanner.Err()
}
