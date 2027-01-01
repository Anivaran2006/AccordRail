package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func testConfig() Config {
	return Config{
		MaxSize:      1024,
		AllowedTypes: []string{"application/pdf"},
	}
}

func pdfContent() []byte {
	return []byte("%PDF-1.7\nEvidence test content")
}

func TestValidate(t *testing.T) {
	content := pdfContent()
	sum := sha256.Sum256(content)
	checksum := hex.EncodeToString(sum[:])

	tests := []struct {
		name     string
		content  []byte
		filename string
		size     int64
		media    string
		checksum string
		wantErr  error
	}{
		{
			name:     "valid PDF",
			content:  content,
			filename: "evidence.pdf",
			size:     int64(len(content)),
			media:    "application/pdf",
			checksum: checksum,
		},
		{
			name:     "empty file",
			content:  []byte{},
			filename: "empty.pdf",
			size:     0,
			media:    "application/pdf",
			wantErr:  ErrEmptyFile,
		},
		{
			name:     "oversized file",
			content:  bytes.Repeat([]byte("A"), 1025),
			filename: "large.pdf",
			size:     1025,
			media:    "application/pdf",
			wantErr:  ErrFileTooLarge,
		},
		{
			name:     "checksum mismatch",
			content:  content,
			filename: "evidence.pdf",
			size:     int64(len(content)),
			media:    "application/pdf",
			checksum: hex.EncodeToString(make([]byte, sha256.Size)),
			wantErr:  ErrChecksumMismatch,
		},
		{
			name:     "unsupported media type",
			content:  content,
			filename: "evidence.pdf",
			size:     int64(len(content)),
			media:    "application/json",
			wantErr:  ErrUnsupportedMediaType,
		},
		{
			name:     "malicious filename",
			content:  content,
			filename: "../evidence.pdf",
			size:     int64(len(content)),
			media:    "application/pdf",
			wantErr:  ErrInvalidFilename,
		},
		{
			name:     "declared size mismatch",
			content:  content,
			filename: "evidence.pdf",
			size:     int64(len(content)) + 1,
			media:    "application/pdf",
			wantErr:  ErrSizeMismatch,
		},
		{
			name:     "actual content exceeds limit",
			content:  bytes.Repeat([]byte("A"), 1025),
			filename: "evidence.pdf",
			size:     100,
			media:    "application/pdf",
			wantErr:  ErrFileTooLarge,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := Validate(
				context.Background(),
				bytes.NewReader(tt.content),
				tt.filename,
				tt.size,
				tt.media,
				tt.checksum,
				testConfig(),
			)

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("expected error %v, got %v", tt.wantErr, err)
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if result.Size != int64(len(content)) {
				t.Errorf("unexpected size: got %d, want %d", result.Size, len(content))
			}

			if result.SHA256 != checksum {
				t.Errorf("unexpected checksum: got %s, want %s", result.SHA256, checksum)
			}

			if result.ContentType != "application/pdf" {
				t.Errorf("unexpected content type: got %s", result.ContentType)
			}
		})
	}
}

func TestValidateDetectsMIMESpoofing(t *testing.T) {
	content := pdfContent()

	config := Config{
		MaxSize:      1024,
		AllowedTypes: []string{"application/pdf", "text/plain"},
	}

	_, err := Validate(
		context.Background(),
		bytes.NewReader(content),
		"evidence.pdf",
		int64(len(content)),
		"text/plain",
		"",
		config,
	)

	if !errors.Is(err, ErrMediaTypeMismatch) {
		t.Fatalf("expected ErrMediaTypeMismatch, got %v", err)
	}
}

func TestValidateRejectsWildcardConfig(t *testing.T) {
	config := Config{
		MaxSize:      1024,
		AllowedTypes: []string{"image/*"},
	}

	_, err := Validate(
		context.Background(),
		bytes.NewReader(pdfContent()),
		"evidence.pdf",
		int64(len(pdfContent())),
		"application/pdf",
		"",
		config,
	)

	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
}

type trackingReader struct {
	reader    io.Reader
	maxRead   int
	totalRead int
}

func (r *trackingReader) Read(p []byte) (int, error) {
	if len(p) > r.maxRead {
		r.maxRead = len(p)
	}

	n, err := r.reader.Read(p)
	r.totalRead += n

	return n, err
}

func TestValidateStreamsContent(t *testing.T) {
	content := bytes.Repeat(pdfContent(), 100)

	reader := &trackingReader{
		reader: bytes.NewReader(content),
	}

	config := Config{
		MaxSize:      int64(len(content)),
		AllowedTypes: []string{"application/pdf"},
	}

	_, err := Validate(
		context.Background(),
		reader,
		"evidence.pdf",
		int64(len(content)),
		"application/pdf",
		"",
		config,
	)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if reader.maxRead > 32*1024 {
		t.Errorf("read buffer too large: %d", reader.maxRead)
	}

	if reader.totalRead != len(content) {
		t.Errorf("unexpected bytes read: got %d, want %d",
			reader.totalRead, len(content))
	}
}

func TestValidateStopsAtSizeLimit(t *testing.T) {
	const maxSize = 100

	content := bytes.Repeat([]byte("A"), maxSize+100)

	reader := &trackingReader{
		reader: bytes.NewReader(content),
	}

	config := Config{
		MaxSize:      maxSize,
		AllowedTypes: []string{"application/pdf"},
	}

	_, err := Validate(
		context.Background(),
		reader,
		"evidence.pdf",
		maxSize,
		"application/pdf",
		"",
		config,
	)

	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("expected ErrFileTooLarge, got %v", err)
	}

	if reader.totalRead > maxSize+1 {
		t.Errorf("read too much content: got %d bytes, maximum allowed %d",
			reader.totalRead, maxSize+1)
	}
}
