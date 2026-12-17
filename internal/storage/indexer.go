package storage

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"sync"
	"sync/atomic"

	"lanshare/internal/protocol"
	"lanshare/internal/security"
)

type hashCacheKey struct {
	relPath     string
	size        int64
	modTimeUnix int64
}

// SharedIndexer enumerates shared/ safely and computes SHA-256 hashes lazily,
// caching digests keyed by (relPath, size, modTimeUnix).
type SharedIndexer struct {
	sharedRoot string

	mu         sync.RWMutex
	cache      map[hashCacheKey]string
	byRelPath  map[string]hashCacheKey
	hashBuilds atomic.Int64
}

// NewSharedIndexer creates a SharedIndexer jailed to sharedRoot.
func NewSharedIndexer(sharedRoot string) *SharedIndexer {
	return &SharedIndexer{
		sharedRoot: sharedRoot,
		cache:      make(map[hashCacheKey]string),
		byRelPath:  make(map[string]hashCacheKey),
	}
}

// List scans shared/ and returns relative-path-only FileMeta entries.
// It NEVER hashes files during directory scan; cached SHA-256 values are attached
// only if an entry's (relPath, size, modTimeUnix) is already present in cache.
func (idx *SharedIndexer) List() ([]protocol.FileMeta, error) {
	entries, err := security.ListSharedFiles(idx.sharedRoot)
	if err != nil {
		return nil, err
	}

	idx.mu.RLock()
	for i := range entries {
		key := hashCacheKey{
			relPath:     entries[i].RelPath,
			size:        entries[i].Size,
			modTimeUnix: entries[i].ModTimeUnix,
		}
		if digest, ok := idx.cache[key]; ok {
			entries[i].SHA256 = digest
		}
	}
	idx.mu.RUnlock()

	return entries, nil
}

// StatFile resolves relPath strictly inside shared/ and returns its FileMeta and full OS path.
func (idx *SharedIndexer) StatFile(relPath string) (protocol.FileMeta, string, error) {
	normRel, err := security.ValidateListingRelPath(relPath)
	if err != nil {
		return protocol.FileMeta{}, "", err
	}
	fullPath, err := security.ResolveSafeFilePath(idx.sharedRoot, normRel)
	if err != nil {
		return protocol.FileMeta{}, "", err
	}
	fi, err := os.Stat(fullPath)
	if err != nil {
		return protocol.FileMeta{}, "", err
	}
	if fi.IsDir() {
		return protocol.FileMeta{}, "", fmt.Errorf("%q is a directory", normRel)
	}

	meta := protocol.FileMeta{
		Name:        path.Base(normRel),
		RelPath:     normRel,
		Size:        fi.Size(),
		ModTimeUnix: fi.ModTime().Unix(),
	}

	key := hashCacheKey{
		relPath:     meta.RelPath,
		size:        meta.Size,
		modTimeUnix: meta.ModTimeUnix,
	}
	idx.mu.RLock()
	if digest, ok := idx.cache[key]; ok {
		meta.SHA256 = digest
	}
	idx.mu.RUnlock()

	return meta, fullPath, nil
}

// HashFile returns the SHA-256 hex digest of relPath inside shared/, computing it
// lazily on demand and caching by (relPath, size, modTimeUnix). When size or
// modTimeUnix changes, stale cache entries for relPath are invalidated and recomputed.
func (idx *SharedIndexer) HashFile(relPath string) (string, error) {
	meta, fullPath, err := idx.StatFile(relPath)
	if err != nil {
		return "", err
	}

	key := hashCacheKey{
		relPath:     meta.RelPath,
		size:        meta.Size,
		modTimeUnix: meta.ModTimeUnix,
	}

	idx.mu.RLock()
	if digest, ok := idx.cache[key]; ok {
		idx.mu.RUnlock()
		return digest, nil
	}
	idx.mu.RUnlock()

	digest, err := ComputeFileSHA256(fullPath)
	if err != nil {
		return "", err
	}
	idx.hashBuilds.Add(1)

	idx.mu.Lock()
	if prevKey, hadPrev := idx.byRelPath[meta.RelPath]; hadPrev && prevKey != key {
		delete(idx.cache, prevKey)
	}
	idx.cache[key] = digest
	idx.byRelPath[meta.RelPath] = key
	idx.mu.Unlock()

	return digest, nil
}

// HashComputations returns the number of times a file was actually hashed (useful for tests/metrics).
func (idx *SharedIndexer) HashComputations() int64 {
	return idx.hashBuilds.Load()
}

// ComputeFileSHA256 streams the file at fullPath through SHA-256 and returns lowercase hex.
func ComputeFileSHA256(fullPath string) (string, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return "", fmt.Errorf("open %q for hashing: %w", fullPath, err)
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash %q: %w", fullPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
