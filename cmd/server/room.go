package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
)

// Load a stable signing key separately from the database containing invite hashes.
func roomKey() ([32]byte, error) {
	var key [32]byte
	configured := os.Getenv("ROOM_INVITE_KEY")
	if configured != "" {
		data, err := base64.StdEncoding.DecodeString(configured)
		if err != nil || len(data) != len(key) {
			return key, errors.New("ROOM_INVITE_KEY must be 32 base64-encoded bytes")
		}
		copy(key[:], data)
		return key, nil
	}
	const path = ".room-invite-key"
	data, err := os.ReadFile(path)
	if err == nil {
		if len(data) != len(key) {
			return key, errors.New("invalid .room-invite-key length")
		}
		copy(key[:], data)
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	rand.Read(key[:])
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return key, err
	}
	_, err = f.Write(key[:])
	closeErr := f.Close()
	if err != nil {
		return key, err
	}
	return key, closeErr
}
