package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/flanksource/commons/xdg"
)

var (
	runtimeCache      = make(map[string]*runtimeInfo)
	runtimeCacheMutex sync.RWMutex
	cacheFilePath     string
)

// openCache loads the cache on first use, so programs that only import this package need no cache directory.
var openCache = sync.OnceValue(func() error {
	file, err := xdg.CacheDir("deps", "runtimes.json")
	if err != nil {
		return err
	}
	cacheFilePath = file
	return loadCacheFromDisk()
})

// getCachedRuntime retrieves cached runtime info for a language, or nil when there is none
func getCachedRuntime(language string) (*runtimeInfo, error) {
	if err := openCache(); err != nil {
		return nil, err
	}
	runtimeCacheMutex.RLock()
	defer runtimeCacheMutex.RUnlock()

	return runtimeCache[language], nil
}

// setCachedRuntime stores runtime info in cache and persists to disk
func setCachedRuntime(language string, info *runtimeInfo) error {
	if err := openCache(); err != nil {
		return err
	}
	runtimeCacheMutex.Lock()
	defer runtimeCacheMutex.Unlock()

	runtimeCache[language] = info
	return saveCacheToDisk()
}

// invalidateCache removes a specific runtime from cache
func invalidateCache(language string) error {
	if err := openCache(); err != nil {
		return err
	}
	runtimeCacheMutex.Lock()
	defer runtimeCacheMutex.Unlock()

	delete(runtimeCache, language)
	return saveCacheToDisk()
}

// loadCacheFromDisk reads the cache file into memory
func loadCacheFromDisk() error {
	if cacheFilePath == "" {
		return nil // No cache path available
	}

	data, err := os.ReadFile(cacheFilePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // Cache file doesn't exist yet, that's okay
		}
		return fmt.Errorf("failed to read cache file: %w", err)
	}

	runtimeCacheMutex.Lock()
	defer runtimeCacheMutex.Unlock()

	if err := json.Unmarshal(data, &runtimeCache); err != nil {
		return fmt.Errorf("failed to parse cache file: %w", err)
	}
	if runtimeCache == nil { // the file holds null
		runtimeCache = make(map[string]*runtimeInfo)
	}

	return nil
}

// saveCacheToDisk writes the cache to disk (caller must hold lock)
func saveCacheToDisk() error {
	if cacheFilePath == "" {
		return nil // No cache path available
	}

	// Ensure cache directory exists
	cacheDir := filepath.Dir(cacheFilePath)
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return fmt.Errorf("failed to create cache directory: %w", err)
	}

	data, err := json.MarshalIndent(runtimeCache, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal cache: %w", err)
	}

	if err := os.WriteFile(cacheFilePath, data, 0644); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	return nil
}
