// Package files implements attachment handling: safe file names, hashed
// transfers with progress, saving downloads, and the hub's file stores.
package files

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrChecksum is returned when received data does not match the announced
// size or SHA-256.
var ErrChecksum = errors.New("file size or checksum mismatch")

// NewID returns a random, unguessable file ID.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// ValidID reports whether id looks like an ID from NewID.
func ValidID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

// SanitizeName turns an untrusted file name into a safe base name: no
// directories, no control or bidi characters, no leading dots, at most 200
// bytes.
func SanitizeName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	// Treat both separators as directory separators, whatever the OS.
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsControl(r), r >= '\u202A' && r <= '\u202E', r >= '\u2066' && r <= '\u2069':
			return -1
		case strings.ContainsRune(`<>:"|?*`, r): // invalid on Windows
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(strings.TrimSpace(name), ".")
	if len(name) > 200 {
		ext := filepath.Ext(name)
		if len(ext) > 20 {
			ext = ""
		}
		cut := 200 - len(ext)
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut] + ext
	}
	if name == "" {
		name = "file"
	}
	return name
}

// HashFile returns the size and hex SHA-256 of the file at path.
func HashFile(path string) (size int64, sum string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	h := sha256.New()
	size, err = io.Copy(h, f)
	return size, hex.EncodeToString(h.Sum(nil)), err
}

// Progress is called with the number of bytes copied so far.
type Progress func(done int64)

// CopyN copies exactly n bytes from src to dst, reporting progress at most
// every 64 KiB, and returns the hex SHA-256 of the data.
func CopyN(dst io.Writer, src io.Reader, n int64, progress Progress) (string, error) {
	h := sha256.New()
	buf := make([]byte, 64<<10)
	var done int64
	for done < n {
		chunk := buf[:min(int64(len(buf)), n-done)]
		k, err := io.ReadFull(src, chunk)
		if k > 0 {
			h.Write(chunk[:k])
			if _, werr := dst.Write(chunk[:k]); werr != nil {
				return "", werr
			}
			done += int64(k)
			if progress != nil {
				progress(done)
			}
		}
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				return "", fmt.Errorf("transfer interrupted after %d of %d bytes", done, n)
			}
			return "", err
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Receive reads exactly size bytes from src into a new file in dir named
// after name (made unique, never overwriting), verifying sum. It returns the
// final path. Partial files are removed on failure.
func Receive(src io.Reader, dir, name string, size int64, sum string, progress Progress) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".tschat-*.part")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // no-op after the rename
	got, err := CopyN(tmp, src, size, progress)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if got != sum {
		return "", ErrChecksum
	}
	return linkUnique(tmp.Name(), dir, SanitizeName(name))
}

// linkUnique moves tmp to dir/name, or "name (1).ext", "name (2).ext", …
// if it exists. It never replaces an existing file.
func linkUnique(tmp, dir, name string) (string, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		candidate := name
		if i > 0 {
			candidate = stem + " (" + strconv.Itoa(i) + ")" + ext
		}
		dst := filepath.Join(dir, candidate)
		// os.Link fails if dst exists, unlike os.Rename.
		if err := os.Link(tmp, dst); err == nil {
			os.Remove(tmp)
			return dst, nil
		} else if !errors.Is(err, os.ErrExist) {
			// Filesystems without hard links: fall back to an exclusive create.
			if _, serr := os.Stat(dst); errors.Is(serr, os.ErrNotExist) {
				if err := os.Rename(tmp, dst); err != nil {
					return "", err
				}
				return dst, nil
			}
		}
	}
	return "", errors.New("could not find a free file name")
}

// HumanSize formats n bytes as e.g. "2.3 MB".
func HumanSize(n int64) string {
	const unit = 1000
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "kMGTPE"[exp])
}

// ParseSize parses sizes like "25MB", "512 KiB", "1.5GB" or "1000".
func ParseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	mult := int64(1)
	for _, u := range []struct {
		suffix string
		m      int64
	}{
		{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000},
		{"K", 1000}, {"M", 1000 * 1000}, {"G", 1000 * 1000 * 1000},
		{"B", 1},
	} {
		if strings.HasSuffix(t, u.suffix) {
			t, mult = strings.TrimSpace(strings.TrimSuffix(t, u.suffix)), u.m
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || f < 0 {
		return 0, fmt.Errorf("invalid size %q (examples: 25MB, 512KiB, 1GB)", s)
	}
	return int64(f * float64(mult)), nil
}
