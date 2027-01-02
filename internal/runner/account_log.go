package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"time"

	"fls-go/internal/platform"
)

// Account stdout and stderr share one pipe per process. Redaction happens
// before writing to the live log, so readers never see an unfiltered file.
type accountProcess struct {
	*platform.ManagedProcess
	reader *os.File
	copied chan error
}

func startAccountProcess(command Command, env []string, output *os.File, secrets []string) (*accountProcess, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: command.Args, WorkingDir: command.WorkingDir, Env: env, Output: writer})
	writer.Close()
	if err != nil {
		reader.Close()
		return nil, err
	}
	p := &accountProcess{ManagedProcess: process, reader: reader, copied: make(chan error, 1)}
	go func() {
		err := copyAccountLog(output, reader, secrets)
		reader.Close()
		p.copied <- err
	}()
	return p, nil
}

func (p *accountProcess) finishLog(exit platform.ProcessExit, err error) (platform.ProcessExit, error) {
	if !exit.TreeReleased {
		return exit, err
	}
	// A detached descendant may still hold the write end after the group exits.
	p.reader.SetReadDeadline(time.Now().Add(5 * time.Second))
	return exit, errors.Join(err, <-p.copied)
}

func (p *accountProcess) Wait(ctx context.Context) (platform.ProcessExit, error) {
	return p.finishLog(p.ManagedProcess.Wait(ctx))
}

func (p *accountProcess) RetryRelease(ctx context.Context) (platform.ProcessExit, error) {
	return p.finishLog(p.ManagedProcess.RetryRelease(ctx))
}

func copyAccountLog(dst io.Writer, src io.Reader, secrets []string) error {
	var patterns [][]byte
	keep := 0
	for _, value := range secrets {
		if value != "" {
			patterns = append(patterns, []byte(value))
			keep = max(keep, len(value)-1)
		}
	}
	buf := make([]byte, 32<<10)
	var pending []byte
	for {
		n, err := src.Read(buf)
		pending = append(pending, buf[:n]...)
		if err != nil && err != io.EOF {
			return err
		}
		// Keep any possible prefix of a secret split across reads. At EOF there
		// is no next chunk, so the entire remainder can be consumed.
		if err == io.EOF {
			keep = 0
		}
		for len(pending) > keep {
			stop, width := len(pending)-keep, 0
			for _, pattern := range patterns {
				if at := bytes.Index(pending, pattern); at >= 0 && (at < stop || at == stop && width > 0 && len(pattern) > width) {
					stop, width = at, len(pattern)
				}
			}
			if stop > 0 {
				if _, writeErr := dst.Write(pending[:stop]); writeErr != nil {
					return writeErr
				}
			}
			if width > 0 {
				if _, writeErr := io.WriteString(dst, "[redacted]"); writeErr != nil {
					return writeErr
				}
			}
			pending = pending[stop+width:]
		}
		if err == io.EOF {
			return nil
		}
	}
}
