package quality

import (
	"context"
	"errors"
	"time"
)

const decoderTimeout = 5 * time.Second

// Each decoder resets its watchdog after reading a complete output sample
// Cancellation must also work while the writer is blocked in the process's stdin
func startDecoderWatchdog(cancel context.CancelCauseFunc, reason string) *time.Timer {
	return time.AfterFunc(decoderTimeout, func() {
		cancel(errors.New(reason))
	})
}
