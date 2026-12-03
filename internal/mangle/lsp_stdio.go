package mangle

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

const (
	lspMaxHeaderBytes  = 8 << 10
	lspMaxMessageBytes = 16 << 20
)

// ServeStdio serves the standalone editor process using exclusive access to
// stdin. Canceling ctx interrupts an idle read. Stdout is owned by the host.
func (s *LSPServer) ServeStdio(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	input, release, err := lspStdin(os.Stdin)
	if err != nil {
		return fmt.Errorf("open LSP stdin: %w", err)
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = input.Close()
		close(interrupted)
	})
	defer func() {
		if !stop() {
			<-interrupted
		}
		release()
	}()
	return s.serveFrames(ctx, input, os.Stdout)
}

func (s *LSPServer) serveFrames(ctx context.Context, input io.Reader, output io.Writer) error {
	reader := bufio.NewReaderSize(input, lspMaxHeaderBytes)
	for !s.shutdownRequested.Load() {
		if err := ctx.Err(); err != nil {
			return err
		}
		body, err := readLSPFrame(reader)
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read LSP message: %w", err)
		}
		var req LSPRequest
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.UseNumber()
		var trailing json.RawMessage
		if decoder.Decode(&req) != nil || decoder.Decode(&trailing) != io.EOF {
			if err := writeLSPFrame(output, &LSPResponse{
				JSONRPC: "2.0",
				Error:   &LSPError{Code: -32700, Message: "Parse error"},
			}); err != nil {
				return err
			}
			continue
		}
		if isDocumentNotification(req.Method) {
			if s.handleDocumentNotification(req) {
				for _, note := range s.notificationsFor(req) {
					if err := writeLSPFrame(output, note); err != nil {
						return err
					}
				}
			}
			continue
		}
		if response := s.handleRequest(req); response != nil {
			if err := writeLSPFrame(output, response); err != nil {
				return err
			}
		}
	}
	return nil
}

func readLSPFrame(r *bufio.Reader) ([]byte, error) {
	length, headerBytes := 0, 0
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("LSP header exceeds %d bytes", lspMaxHeaderBytes)
		}
		if errors.Is(err, io.EOF) && (headerBytes != 0 || len(line) != 0) {
			return nil, io.ErrUnexpectedEOF
		}
		if err != nil {
			return nil, err
		}
		headerBytes += len(line)
		if headerBytes > lspMaxHeaderBytes {
			return nil, fmt.Errorf("LSP header exceeds %d bytes", lspMaxHeaderBytes)
		}
		header := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		if header == "" {
			break
		}
		name, value, ok := strings.Cut(header, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("invalid LSP header")
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			if length != 0 {
				return nil, fmt.Errorf("duplicate LSP Content-Length")
			}
			n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil || n == 0 || n > lspMaxMessageBytes {
				return nil, fmt.Errorf("LSP Content-Length must be between 1 and %d bytes", lspMaxMessageBytes)
			}
			length = int(n)
		}
	}
	if length == 0 {
		return nil, fmt.Errorf("missing LSP Content-Length")
	}
	body := make([]byte, length)
	_, err := io.ReadFull(r, body)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return body, err
}

func writeLSPFrame(w io.Writer, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode LSP message: %w", err)
	}
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(body))
	if n, err := io.WriteString(w, header); err != nil {
		return fmt.Errorf("write LSP header: %w", err)
	} else if n != len(header) {
		return fmt.Errorf("write LSP header: %w", io.ErrShortWrite)
	}
	if n, err := w.Write(body); err != nil {
		return fmt.Errorf("write LSP body: %w", err)
	} else if n != len(body) {
		return fmt.Errorf("write LSP body: %w", io.ErrShortWrite)
	}
	return nil
}
