// Package quality analyzes the media content of incoming streams.
package quality

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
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

// SilenceAnalyzer reports silence episodes in a single publisher's audio.
type SilenceAnalyzer struct {
	frames     chan audioPacket
	seq        uint64
	cancel     context.CancelFunc
	done       chan struct{}
	setSilence func(float64)
}

// NewSilenceAnalyzer starts monitoring the named stream until Close is called.
func NewSilenceAnalyzer(stream string) *SilenceAnalyzer {
	ctx, cancel := context.WithCancel(context.Background())
	a := &SilenceAnalyzer{
		frames:     make(chan audioPacket, audioQueueSize),
		cancel:     cancel,
		done:       make(chan struct{}),
		setSilence: metrics.NewAudioSilenceGauge(stream).Set,
	}
	go func() {
		defer close(a.done)
		a.run(ctx, slog.Default().With("stream", stream))
	}()
	return a
}

// OfferAAC queues a copy of one ADTS-framed AAC packet if space is available
func (a *SilenceAnalyzer) OfferAAC(frame []byte) {
	a.seq++
	if len(a.frames) < cap(a.frames) {
		a.frames <- audioPacket{data: bytes.Clone(frame), seq: a.seq}
	}
}

func (a *SilenceAnalyzer) Close() {
	a.cancel()
	<-a.done
}

func (a *SilenceAnalyzer) run(ctx context.Context, logger *slog.Logger) {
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
	}()
	resetDecoder := func(reason error) {
		if ctx.Err() == nil {
			logger.Warn("audio_analysis_unavailable", "reason", reason)
		}
		timer.Stop()
		decoder.stop()
		a.setSilence(-1)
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

type audioDecoder struct {
	input  io.WriteCloser
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func (d *audioDecoder) stop() {
	if d != nil {
		d.cancel()
		<-d.done
	}
}

func (a *SilenceAnalyzer) startAudioDecoder(parent context.Context, logger *slog.Logger) (*audioDecoder, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-xerror",
		"-f", "aac", "-probesize", "32", "-analyzeduration", "0", "-i", "pipe:0",
		"-af", "ametadata=mode=add:key=audio_ready:value=1:enable='eq(n,0)',silencedetect=n=-50dB:d=5,ametadata=mode=print:file=-:direct=1", "-f", "null", "-")
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		_ = input.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	d := &audioDecoder{input: input, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(d.done)
		scanErr := a.logSilenceEvents(output, logger)
		cancel()
		d.err = errors.Join(scanErr, cmd.Wait())
		if d.err == nil {
			d.err = errors.New("audio decoder exited")
		}
	}()
	return d, nil
}

func (a *SilenceAnalyzer) logSilenceEvents(output io.Reader, logger *slog.Logger) error {
	scanner := bufio.NewScanner(output)
	var start float64
	for scanner.Scan() {
		line := scanner.Text()
		if line == "audio_ready=1" {
			a.setSilence(0)
			continue
		}
		key, raw, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(key, "lavfi.silence_") {
			continue
		}
		value, parseErr := strconv.ParseFloat(raw, 64)
		if parseErr != nil {
			continue
		}
		switch key {
		case "lavfi.silence_start":
			a.setSilence(1)
			start = value
			logger.Info("audio_silence_started", "audio_offset_seconds", start)
		case "lavfi.silence_end":
			a.setSilence(0)
			logger.Info("audio_silence_ended", "audio_offset_seconds", value, "duration_seconds", value-start)
		}
	}
	return scanner.Err()
}
