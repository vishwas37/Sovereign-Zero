package cluster

import (
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"os"
	"syscall"
)

// Keep the existing signed encoding. Decode incoming envelopes with exact
// field names and array lengths, rejecting duplicate and unknown fields.
func decode(raw []byte, dst any) error {
	return jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true))
}

// Check the descriptor we actually opened. The parent directory is trusted.
// Never wait for a pipe or follow a final symlink in a role home.
func regularFile(path string, flags int) (*os.File, error) {
	f, err := os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("expected a regular network file")
	}
	return f, nil
}

func readSetup(path string) ([]byte, error) {
	f, err := regularFile(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("network setup file exceeds 512 KiB")
	}
	return data, nil
}

func readState(path string) ([]byte, error) {
	f, err := regularFile(path, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
