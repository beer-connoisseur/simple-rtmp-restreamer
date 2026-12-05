package quality

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
)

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

func (a *AudioAnalyzer) startAudioDecoder(parent context.Context, logger *slog.Logger) (*audioDecoder, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-xerror",
		"-f", "aac", "-probesize", "32", "-analyzeduration", "0", "-i", "pipe:0",
		"-af", silenceMetadataFilter,
		"-ar", strconv.Itoa(noiseSampleRate), "-ac", "1", "-f", "s16le", "pipe:1")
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
	metadata, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		_ = input.Close()
		_ = output.Close()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	d := &audioDecoder{input: input, cancel: cancel, done: make(chan struct{})}
	noiseDone := make(chan error, 1)
	go func() {
		noiseDone <- detectWhiteNoise(output, logger, a.setWhiteNoise)
		cancel()
	}()
	go func() {
		defer close(d.done)
		scanErr := a.logSilenceEvents(metadata, logger)
		cancel()
		d.err = errors.Join(scanErr, <-noiseDone, cmd.Wait())
		if d.err == nil {
			d.err = errors.New("audio decoder exited")
		}
	}()
	return d, nil
}
