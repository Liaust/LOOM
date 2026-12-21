package correlation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"regexp"
	"strings"
)

const Header = "X-Loom-Correlation-ID"

var validHeader = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)

func FromHeader(value string) string {
	if !validHeader.MatchString(value) {
		return New()
	}
	return value
}

type contextKey struct{}

func New() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "corr_unavailable"
	}
	return "corr_" + hex.EncodeToString(b[:])
}

func Normalize(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return New()
	}
	return value
}

func WithContext(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, contextKey{}, Normalize(id))
}

func FromContext(ctx context.Context) string {
	value, _ := ctx.Value(contextKey{}).(string)
	return Normalize(value)
}
