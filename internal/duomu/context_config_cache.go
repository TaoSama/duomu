package duomu

import (
	"os"
	"sync"
	"time"
)

type contextConfigCache[T any] struct {
	sync.Mutex
	files map[string]contextConfigFile[T]
}

type contextConfigFile[T any] struct {
	mod   time.Time
	size  int64
	value T
}

func (c *contextConfigCache[T]) load(path string, parse func([]byte) T) T {
	c.Lock()
	defer c.Unlock()

	info, err := os.Stat(path)
	if err != nil {
		delete(c.files, path)
		var zero T
		return zero
	}
	if f, ok := c.files[path]; ok && f.size == info.Size() && f.mod.Equal(info.ModTime()) {
		return f.value
	}
	b, err := os.ReadFile(path)
	if err != nil {
		var zero T
		return zero
	}
	if c.files == nil {
		c.files = make(map[string]contextConfigFile[T])
	}
	value := parse(b)
	c.files[path] = contextConfigFile[T]{mod: info.ModTime(), size: info.Size(), value: value}
	return value
}
