// Package secret reads API keys from files, such as systemd credentials.
package secret

import (
	"fmt"
	"os"
	"strings"
)

// Read returns the key in the file at path, without surrounding whitespace. Environment variables
// in path are expanded, so "$CREDENTIALS_DIRECTORY/morph" names a systemd credential. Errors name
// the file but never its content.
func Read(path string) (string, error) {
	expanded := os.ExpandEnv(path)
	data, err := os.ReadFile(expanded)
	if err != nil {
		return "", fmt.Errorf("reading key file: %w", err)
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("key file %s is empty", expanded)
	}
	return key, nil
}
