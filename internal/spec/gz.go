package spec

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
)

// Compress gzips data deterministically: best compression, zero mtime, no
// file name, so the same input always yields the same bytes. Both the
// embedded snapshot and `xcli spec update` are written with it.
func Compress(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	// Header left zero: ModTime 0, empty Name and Comment.
	if _, err := zw.Write(data); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Decompress returns data unchanged when it is not gzip, else its contents.
func Decompress(data []byte) ([]byte, error) {
	if len(data) < 2 || data[0] != 0x1f || data[1] != 0x8b {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("spec: gzip: %w", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("spec: gzip: %w", err)
	}
	return out, nil
}
