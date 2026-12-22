package dataset

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// tmpMaxAge is the age at which a leftover temporary file is deleted. A younger
// one may belong to another nixls process that is still writing it.
const tmpMaxAge = time.Hour

// header is the first line of a cache file; the rest is the encoded index. The
// file says what it holds and when it was downloaded, so neither its name nor its
// modification time has to be trusted.
type header struct {
	Channel string    `json:"channel"`
	Version int       `json:"version"`
	Fetched time.Time `json:"fetched"`
}

func (s *Store[T]) cachePath(channel string) string {
	return filepath.Join(s.dir, s.spec.Kind, channel+".cache")
}

// readCache returns the cached dataset for channel and its download time. Every
// file that is not a complete dataset for this channel and format is an error.
func (s *Store[T]) readCache(channel string) (ix T, fetched time.Time, err error) {
	if s.dir == "" {
		return ix, fetched, os.ErrNotExist
	}
	data, err := os.ReadFile(s.cachePath(channel))
	if err != nil {
		return ix, fetched, err
	}
	first, body, _ := bytes.Cut(data, []byte("\n"))
	var h header
	if err := json.Unmarshal(first, &h); err != nil {
		return ix, fetched, fmt.Errorf("bad header: %w", err)
	}
	if h.Channel != channel || h.Version != s.spec.Version {
		return ix, fetched, errors.New("written for another channel or format")
	}
	if h.Fetched.After(time.Now()) {
		return ix, fetched, errors.New("download time is in the future")
	}
	ix, err = s.spec.Restore(body)
	if err != nil {
		return ix, fetched, err
	}
	if ix.Len() < s.spec.Min {
		return ix, fetched, fmt.Errorf("has %d entries, want at least %d", ix.Len(), s.spec.Min)
	}
	return ix, h.Fetched, nil
}

// writeCache replaces the cache file for channel in one rename, so a reader never
// sees a partial file.
func (s *Store[T]) writeCache(channel string, body []byte) error {
	first, err := json.Marshal(header{Channel: channel, Version: s.spec.Version, Fetched: time.Now()})
	if err != nil {
		return err
	}
	path := s.cachePath(channel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "dataset-*.tmp")
	if err != nil {
		return err
	}
	_, err = tmp.Write(append(first, '\n'))
	if err == nil {
		_, err = tmp.Write(body)
	}
	err = errors.Join(err, tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// sweep deletes temporary files that an interrupted write left behind.
func (s *Store[T]) sweep() {
	if s.dir == "" {
		return
	}
	names, _ := filepath.Glob(filepath.Join(s.dir, s.spec.Kind, "dataset-*.tmp"))
	for _, name := range names {
		if info, err := os.Stat(name); err == nil && time.Since(info.ModTime()) > tmpMaxAge {
			os.Remove(name)
		}
	}
}
