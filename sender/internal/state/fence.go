package state

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
)

const (
	FenceFile        = "state.json"
	maxSessionLength = 100
)

type Fence struct {
	Session    string `json:"session"`
	Generation int64  `json:"generation"`
}

func NewFence() Fence {
	return Fence{Session: rand.Text()}
}

func LoadFence(path string) (Fence, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return NewFence(), nil
	}
	if err != nil {
		return Fence{}, fmt.Errorf("load %s: %w", path, err)
	}
	var f Fence
	if err := json.Unmarshal(data, &f); err != nil {
		return Fence{}, fmt.Errorf("load %s: %w", path, err)
	}
	if n := len(f.Session); n < 1 || n > maxSessionLength {
		return Fence{}, fmt.Errorf("load %s: session must be 1 to %d characters", path, maxSessionLength)
	}
	if f.Generation < 0 {
		return Fence{}, fmt.Errorf("load %s: generation must not be negative", path)
	}
	return f, nil
}

func WriteFence(path string, f Fence) error {
	err := writeAtomic(path, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(f)
	})
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
