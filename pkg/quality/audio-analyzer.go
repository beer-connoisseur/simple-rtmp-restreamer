// Package quality analyzes the media content of incoming streams.
package quality

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"time"

	"github.com/kbats183/simple-rtmp-restreamer/pkg/metrics"
)

const (
	audioTimeout   = 5 * time.Second
	audioQueueSize = 128
)

type audioPacket struct {
	data []byte
	seq  uint64
}

// AudioAnalyzer reports silence and white noise episodes in a single publisher's audio
type AudioAnalyzer struct {
	frames        chan audioPacket
	seq           uint64
	cancel        context.CancelFunc
	done          chan struct{}
	setSilence    func(float64)
	setWhiteNoise func(float64)
}

// NewSilenceAnalyzer starts monitoring the named stream until Close is called
func NewSilenceAnalyzer(stream string) *SilenceAnalyzer {
	return NewAudioAnalyzer(stream)
}

type SilenceAnalyzer = AudioAnalyzer

// NewAudioAnalyzer starts monitoring the named stream until Close is called
func NewAudioAnalyzer(stream string) *AudioAnalyzer {
	ctx, cancel := context.WithCancel(context.Background())
	silence, whiteNoise := metrics.NewAudioQualityGauges(stream)
	a := &AudioAnalyzer{
		frames:        make(chan audioPacket, audioQueueSize),
		cancel:        cancel,
		done:          make(chan struct{}),
		setSilence:    silence.Set,
		setWhiteNoise: whiteNoise.Set,
	}
	go func() {
		defer close(a.done)
		a.run(ctx, slog.Default().With("stream", stream))
	}()
	return a
}

// OfferAAC queues a copy of one ADTS-framed AAC packet if space is available
func (a *AudioAnalyzer) OfferAAC(frame []byte) {
	a.seq++
	if len(a.frames) < cap(a.frames) {
		a.frames <- audioPacket{data: bytes.Clone(frame), seq: a.seq}
	}
}

func (a *AudioAnalyzer) Close() {
	a.cancel()
	<-a.done
}

func (a *AudioAnalyzer) run(ctx context.Context, logger *slog.Logger) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		logger.Warn("audio_analysis_unavailable", "reason", err)
		return
	}
	timer := time.NewTimer(audioTimeout)
	defer timer.Stop()
	var retryAfter time.Time
	var decoder *audioDecoder
	defer func() {
		decoder.stop()
		a.setSilence(-1)
		a.setWhiteNoise(-1)
	}()
	resetDecoder := func(reason error) {
		if ctx.Err() == nil {
			logger.Warn("audio_analysis_unavailable", "reason", reason)
		}
		timer.Stop()
		decoder.stop()
		a.setSilence(-1)
		a.setWhiteNoise(-1)
		decoder = nil
		retryAfter = time.Now().Add(time.Second)
	}
	var lastSeq uint64
	for ctx.Err() == nil {
		var exited <-chan struct{}
		if decoder != nil {
			exited = decoder.done
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			err := errors.New("no AAC frames")
			if decoder == nil {
				logger.Warn("audio_analysis_unavailable", "reason", err)
				continue
			}
			resetDecoder(err)
		case <-exited:
			resetDecoder(decoder.err)
		case packet := <-a.frames:
			if time.Now().Before(retryAfter) {
				continue
			}
			if decoder == nil {
				started, err := a.startAudioDecoder(ctx, logger)
				if err != nil {
					resetDecoder(err)
					continue
				}
				decoder = started
			} else if packet.seq != lastSeq+1 {
				resetDecoder(errors.New("analysis queue dropped audio"))
				continue
			}
			if _, err := decoder.input.Write(packet.data); err != nil {
				resetDecoder(err)
				continue
			}
			lastSeq = packet.seq
			timer.Reset(audioTimeout)
		}
	}
}
