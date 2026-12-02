// Package command wires configuration, keys and RPC connections for the keeper binaries.
package command

import (
	"crypto/ecdsa"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/ethereum/go-ethereum/crypto"
)

func readKey(env string) (*ecdsa.PrivateKey, error) {
	path := os.Getenv(env)
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%s must point to an absolute key file outside the repository", env)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("%s key file is unavailable", env)
	}
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return nil, fmt.Errorf("%s key file must be outside the repository", env)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must point to a regular key file", env)
	}
	// #nosec G304 -- The operator supplies a key path outside the repository.
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s key file could not be opened", env)
	}
	defer func() { _ = file.Close() }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s key file must be accessible only to its owner", env)
	}
	raw, err := io.ReadAll(io.LimitReader(file, 67))
	if err != nil || len(raw) > 66 {
		return nil, fmt.Errorf("%s key file could not be loaded", env)
	}
	key, err := crypto.HexToECDSA(strings.TrimRight(string(raw), "\r\n"))
	if err != nil {
		return nil, fmt.Errorf("%s key file could not be loaded", env)
	}
	return key, nil
}
