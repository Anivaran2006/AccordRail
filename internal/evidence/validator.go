package evidence

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"unicode"
)

var (
	ErrInvalidConfig        = errors.New("evidence: invalid validation config")
	ErrInvalidFilename      = errors.New("evidence: invalid filename")
	ErrInvalidDeclaredSize  = errors.New("evidence: invalid declared size")
	ErrSizeMismatch         = errors.New("evidence: declared size does not match content")
	ErrEmptyFile            = errors.New("evidence: file is empty")
	ErrFileTooLarge         = errors.New("evidence: file exceeds maximum size")
	ErrUnsupportedMediaType = errors.New("evidence: unsupported media type")
	ErrMediaTypeMismatch    = errors.New("evidence: declared media type does not match content")
	ErrInvalidChecksum      = errors.New("evidence: invalid SHA-256 checksum")
	ErrChecksumMismatch     = errors.New("evidence: checksum mismatch")
)

type Config struct {
	MaxSize int64

	// AllowedTypes contains exact MIME types.
	// Unknown or unlisted detected types are rejected.
	// Wildcard types such as image/* are not allowed.
	AllowedTypes []string
}

type Result struct {
	Size        int64
	ContentType string
	SHA256      string
}

// Validate verifies uploaded content without buffering the entire file.
// The filename is validated but is never used as a filesystem path.
// declaredSize and declaredType are untrusted client metadata.
func Validate(
	ctx context.Context,
	reader io.Reader,
	filename string,
	declaredSize int64,
	declaredType string,
	expectedChecksum string,
	config Config,
) (Result, error) {
	if ctx == nil || reader == nil ||
		config.MaxSize <= 0 || len(config.AllowedTypes) == 0 {
		return Result{}, ErrInvalidConfig
	}

	if err := validateFilename(filename); err != nil {
		return Result{}, err
	}

	if declaredSize < 0 {
		return Result{}, ErrInvalidDeclaredSize
	}
	if declaredSize == 0 {
		return Result{}, ErrEmptyFile
	}
	if declaredSize > config.MaxSize {
		return Result{}, ErrFileTooLarge
	}

	allowed := make(map[string]struct{}, len(config.AllowedTypes))

	for _, value := range config.AllowedTypes {
		mediaType, _, err := mime.ParseMediaType(value)
		if err != nil || mediaType == "" || strings.Contains(mediaType, "*") {
			return Result{}, ErrInvalidConfig
		}

		allowed[strings.ToLower(mediaType)] = struct{}{}
	}

	declared, _, err := mime.ParseMediaType(declaredType)
	if err != nil || declared == "" {
		return Result{}, ErrUnsupportedMediaType
	}

	declared = strings.ToLower(declared)

	if _, ok := allowed[declared]; !ok {
		return Result{}, ErrUnsupportedMediaType
	}

	var expected []byte

	if expectedChecksum != "" {
		expected, err = hex.DecodeString(expectedChecksum)
		if err != nil || len(expected) != sha256.Size {
			return Result{}, ErrInvalidChecksum
		}
	}

	hash := sha256.New()
	buffer := make([]byte, 32*1024)
	header := make([]byte, 0, 512)

	var size int64

	for {
		if err := ctx.Err(); err != nil {
			return Result{}, fmt.Errorf("evidence: validation canceled: %w", err)
		}

		remaining := config.MaxSize - size
		readBuffer := buffer

		// Read at most one byte beyond the configured limit.
		if remaining < int64(len(readBuffer)) {
			readBuffer = readBuffer[:int(remaining)+1]
		}

		n, readErr := reader.Read(readBuffer)

		if n > 0 {
			size += int64(n)

			if size > config.MaxSize {
				return Result{}, ErrFileTooLarge
			}

			if len(header) < 512 {
				needed := 512 - len(header)
				if n < needed {
					needed = n
				}
				header = append(header, readBuffer[:needed]...)
			}

			if _, err := hash.Write(readBuffer[:n]); err != nil {
				return Result{}, fmt.Errorf("evidence: hash content: %w", err)
			}
		}

		if readErr == io.EOF {
			break
		}

		if readErr != nil {
			return Result{}, fmt.Errorf("evidence: read content: %w", readErr)
		}

		if n == 0 {
			return Result{}, io.ErrNoProgress
		}
	}

	if size == 0 {
		return Result{}, ErrEmptyFile
	}

	if size != declaredSize {
		return Result{}, ErrSizeMismatch
	}

	detected := strings.ToLower(
		strings.Split(http.DetectContentType(header), ";")[0],
	)

	if _, ok := allowed[detected]; !ok {
		return Result{}, ErrUnsupportedMediaType
	}

	if declared != detected {
		return Result{}, ErrMediaTypeMismatch
	}

	checksum := hash.Sum(nil)

	if expected != nil &&
		subtle.ConstantTimeCompare(checksum, expected) != 1 {
		return Result{}, ErrChecksumMismatch
	}

	return Result{
		Size:        size,
		ContentType: detected,
		SHA256:      hex.EncodeToString(checksum),
	}, nil
}

func validateFilename(filename string) error {
	if filename == "" || filename == "." || filename == ".." {
		return ErrInvalidFilename
	}

	if strings.ContainsAny(filename, `/\:`) {
		return ErrInvalidFilename
	}

	for _, r := range filename {
		if unicode.IsControl(r) {
			return ErrInvalidFilename
		}
	}

	return nil
}
