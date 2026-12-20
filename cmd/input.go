package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"josvisser.nl/erwtensoep/internal/progress"
)

// Prompts share the command's lifetime. Poll stdin instead of leaving a
// goroutine blocked in Read after cancellation. Keep the original *os.File
// available for terminal detection, raw mode and password input.
func commandInput(cmd *cobra.Command) io.Reader {
	in := cmd.InOrStdin()
	file, ok := in.(*os.File)
	if !ok || cmd.Context() == nil || cmd.Context().Done() == nil {
		return in
	}
	return promptReader{ctx: cmd.Context(), file: file}
}

type promptReader struct {
	ctx  context.Context
	file *os.File
}

func (r promptReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	fd := []unix.PollFd{{Fd: int32(r.file.Fd()), Events: unix.POLLIN}}
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		n, err := unix.Poll(fd, 150)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n > 0 {
			return r.file.Read(p)
		}
	}
}

func writePrompt(cmd *cobra.Command, text string) {
	if progressMode == "json" {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(progress.Event{Operation: cmd.Name(), Phase: "prompt", Detail: text})
	} else {
		fmt.Fprint(cmd.ErrOrStderr(), text)
	}
}
