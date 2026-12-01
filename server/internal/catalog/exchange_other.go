//go:build !linux

package catalog

import "errors"

// exchange needs Linux's renameat2. Elsewhere a plain v1 directory stays until someone moves it.
func exchange(a, b string) error {
	return errors.New("only Linux swaps a plain v1 directory for generations in one step; move v1 aside and refresh again")
}
