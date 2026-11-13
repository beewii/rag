package config

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

// ByteSize is a number of bytes, written plain or with a binary unit: KiB,
// MiB or GiB.
type ByteSize int64

const (
	KiB ByteSize = 1 << 10
	MiB ByteSize = 1 << 20
	GiB ByteSize = 1 << 30
)

var errByteSize = errors.New("a size is a whole number of bytes, KiB, MiB or GiB")

// UnmarshalText reads a size. Its error never quotes the value.
func (s *ByteSize) UnmarshalText(text []byte) error {
	value := strings.TrimSpace(string(text))
	unit := ByteSize(1)
	for _, suffix := range []struct {
		name string
		size ByteSize
	}{{"KiB", KiB}, {"MiB", MiB}, {"GiB", GiB}} {
		if number, ok := strings.CutSuffix(value, suffix.name); ok {
			value, unit = strings.TrimSpace(number), suffix.size
			break
		}
	}
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number < 0 || number > math.MaxInt64/int64(unit) {
		return errByteSize
	}
	*s = ByteSize(number) * unit
	return nil
}
