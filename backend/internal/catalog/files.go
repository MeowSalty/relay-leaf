package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Download owns a validated temporary file until it is installed or discarded.
type Download struct {
	snapshot Snapshot
	temp     string
}

func (d *Download) Snapshot() Snapshot { return d.snapshot }

func (d *Download) Discard() {
	if d.temp != "" {
		_ = os.Remove(d.temp)
	}
}

func (d *Download) Install(dir string) error {
	path, err := catalogPath(dir, d.snapshot.hash)
	if err != nil {
		return err
	}
	if err := os.Rename(d.temp, path); err != nil {
		return fmt.Errorf("install Models.dev catalog: %w", err)
	}
	d.temp = ""
	return nil
}

func FetchModelsDev(ctx context.Context, client *http.Client, dir string) (*Download, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	body, err := openPage(ctx, client, ModelsDevURL, nil)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create Models.dev directory: %w", err)
	}
	file, err := os.CreateTemp(dir, ".models-dev-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("stage Models.dev catalog: %w", err)
	}
	download := &Download{temp: file.Name()}
	snapshot, err := writeCatalog(ctx, file, body)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		download.Discard()
		return nil, errors.Join(err, closeErr)
	}
	snapshot.FetchedAt = time.Now().UTC()
	download.snapshot = snapshot
	return download, nil
}

func writeCatalog(ctx context.Context, file *os.File, body io.Reader) (Snapshot, error) {
	n, err := io.Copy(file, io.LimitReader(body, maxCatalogBytes+1))
	if err != nil {
		var local *os.PathError
		if errors.As(err, &local) {
			return Snapshot{}, fmt.Errorf("write Models.dev catalog: %w", err)
		}
		return Snapshot{}, upstreamIOFailure(ctx, err, UpstreamInvalidResponse)
	}
	if n > maxCatalogBytes {
		return Snapshot{}, &UpstreamFailure{Kind: UpstreamResponseTooLarge}
	}
	if err := file.Sync(); err != nil {
		return Snapshot{}, fmt.Errorf("sync Models.dev catalog: %w", err)
	}
	// Reuse the open handle to avoid racing Windows file scanners on reopen.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return Snapshot{}, fmt.Errorf("rewind Models.dev catalog: %w", err)
	}
	return readCatalog(file)
}

func readCatalog(file *os.File) (Snapshot, error) {
	raw, err := io.ReadAll(io.LimitReader(file, maxCatalogBytes+1))
	if err != nil {
		return Snapshot{}, fmt.Errorf("read Models.dev catalog: %w", err)
	}
	return ParseModelsDev(raw)
}

func catalogPath(dir, hash string) (string, error) {
	if len(hash) != sha256.Size*2 {
		return "", errors.New("invalid Models.dev content hash")
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", errors.New("invalid Models.dev content hash")
	}
	return filepath.Join(dir, "models-dev-"+hash+".json"), nil
}

func LoadModelsDev(dir, hash string) (Snapshot, error) {
	path, err := catalogPath(dir, hash)
	if err != nil {
		return Snapshot{}, err
	}
	file, err := os.Open(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("open Models.dev catalog: %w", err)
	}
	defer file.Close()
	snapshot, err := readCatalog(file)
	if err != nil {
		return Snapshot{}, err
	}
	if snapshot.hash != hash {
		return Snapshot{}, errors.New("Models.dev catalog content hash mismatch")
	}
	return snapshot, nil
}

func RemoveModelsDev(dir, hash string) {
	if path, err := catalogPath(dir, hash); err == nil {
		_ = os.Remove(path)
	}
}
