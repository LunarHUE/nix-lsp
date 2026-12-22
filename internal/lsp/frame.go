package lsp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

const (
	contentLengthHeader = "content-length"

	maxHeaderLine = 8 << 10
	maxBodyLength = 64 << 20
)

var errHeaderTooLong = errors.New("header line too long")

// Reader reads LSP messages framed with Content-Length headers.
type Reader struct {
	r *bufio.Reader
}

func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, maxHeaderLine)}
}

// ReadMessage reads one frame and decodes it. A *DecodeError leaves the stream
// in sync, so the caller may read on. Any other error is final.
func (r *Reader) ReadMessage() (*Message, error) {
	body, err := r.ReadFrame()
	if err != nil {
		return nil, err
	}
	return DecodeMessage(body)
}

// ReadFrame returns the next message body. It returns io.EOF only when the
// stream ends between frames. After any error the stream cannot be
// resynchronised.
func (r *Reader) ReadFrame() ([]byte, error) {
	length, err := r.readContentLength()
	if err != nil {
		return nil, err
	}

	// The buffer grows as bytes arrive, so a false length costs nothing.
	var body bytes.Buffer
	if _, err := io.CopyN(&body, r.r, length); err != nil {
		return nil, fmt.Errorf("read message body: %w", unexpectedEOF(err))
	}
	return body.Bytes(), nil
}

func (r *Reader) readContentLength() (int64, error) {
	length := int64(-1)
	for first := true; ; first = false {
		raw, err := r.r.ReadSlice('\n')
		if err != nil {
			if err == io.EOF && first && len(raw) == 0 {
				return 0, io.EOF
			}
			if err == bufio.ErrBufferFull {
				err = errHeaderTooLong
			}
			return 0, fmt.Errorf("read header: %w", unexpectedEOF(err))
		}

		line := strings.TrimRight(string(raw), "\r\n")
		if line == "" {
			if length < 0 {
				return 0, errors.New("missing Content-Length header")
			}
			return length, nil
		}

		name, value, ok := strings.Cut(line, ":")
		if !ok {
			return 0, fmt.Errorf("malformed header line %q", line)
		}
		if strings.ToLower(strings.TrimSpace(name)) != contentLengthHeader {
			continue
		}

		// ParseUint accepts digits only: no sign, and no underscores in base 10.
		value = strings.TrimSpace(value)
		parsed, err := strconv.ParseUint(value, 10, 63)
		if err != nil {
			return 0, fmt.Errorf("invalid Content-Length %q", value)
		}
		if parsed > maxBodyLength {
			return 0, fmt.Errorf("Content-Length %d exceeds the limit of %d", parsed, maxBodyLength)
		}
		length = int64(parsed)
	}
}

func unexpectedEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// Writer writes LSP messages framed with Content-Length headers.
type Writer struct {
	mu sync.Mutex
	w  io.Writer
}

func NewWriter(w io.Writer) *Writer {
	return &Writer{w: w}
}

func (w *Writer) WriteMessage(msg any) error {
	body, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode json-rpc message: %w", err)
	}
	return w.WriteFrame(body)
}

func (w *Writer) WriteFrame(body []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if _, err := fmt.Fprintf(w.w, "Content-Length: %d\r\n\r\n", len(body)); err != nil {
		return fmt.Errorf("write header: %w", err)
	}
	if _, err := w.w.Write(body); err != nil {
		return fmt.Errorf("write body: %w", err)
	}
	return nil
}
