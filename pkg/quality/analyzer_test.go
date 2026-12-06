package quality

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/yapingcat/gomedia/go-codec"
)

func TestAnalyzerRetriesOnNextDecodablePacket(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var attempts int
		var written []uint64
		start := func(parent context.Context, _ codec.CodecID) (*decoder, error) {
			attempts++
			if attempts == 1 {
				return nil, exec.ErrNotFound
			}
			ctx, cancel := context.WithCancelCause(parent)
			d := &decoder{cancel: cancel, done: make(chan struct{}), write: func(p mediaPacket) error {
				written = append(written, p.seq)
				if p.seq == 5 {
					return errors.New("broken pipe")
				}
				return nil
			}}
			go func() { <-ctx.Done(); close(d.done) }()
			return d, nil
		}
		var unavailable int
		a := newAnalyzer(16, slog.New(slog.NewTextHandler(io.Discard, nil)), "unavailable", start, func() { unavailable++ })
		defer a.Close()
		offer := func(canStart bool) {
			a.offer(mediaPacket{canStart: canStart})
			synctest.Wait()
		}
		offer(false) // No process before the first decodable packet.
		offer(true)  // FFmpeg is unavailable.
		offer(true)  // Retry delay.
		time.Sleep(time.Second)
		offer(false) // Still waiting for a decodable packet.
		offer(true)  // Decoder starts, but the write fails.
		time.Sleep(time.Second)
		offer(true)
		offer(false) // Inter frames are accepted once the decoder is running.
		if attempts != 3 || unavailable != 2 || !slices.Equal(written, []uint64{5, 6, 7}) {
			t.Fatalf("attempts %d, unavailable %d, written %v", attempts, unavailable, written)
		}
	})
}
