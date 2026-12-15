package duomu

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type agyDeleteCache struct {
	name string
	data []byte
	mode os.FileMode
}

func planAgyDeleteCaches(root *os.Root, id string) ([]agyDeleteCache, error) {
	var out []agyDeleteCache
	for _, name := range []string{
		"jetbox_summaries_proto.pb",
		filepath.Join("cache", "conversation_metadata.json"),
		filepath.Join("cache", "last_conversations.json"),
	} {
		info, err := root.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("Antigravity 会话缓存不是普通文件")
		}
		b, err := root.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var changed bool
		switch name {
		case "jetbox_summaries_proto.pb":
			b, changed, err = agyRemoveSummarySnapshot(b, id)
		default:
			b, changed, err = agyRemoveJSONCache(b, id, filepath.Base(name) == "last_conversations.json")
		}
		if err != nil {
			return nil, fmt.Errorf("读取 Antigravity 会话缓存 %s：%w", name, err)
		}
		if changed {
			out = append(out, agyDeleteCache{name, b, info.Mode().Perm()})
		}
	}
	return out, nil
}

func (c agyDeleteCache) replace(root *os.Root) error {
	tmp := filepath.Join(filepath.Dir(c.name), ".collie-delete-"+rand.Text())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(c.mode); err != nil {
		return errors.Join(err, f.Close(), root.Remove(tmp))
	}
	if _, err := f.Write(c.data); err != nil {
		return errors.Join(err, f.Close(), root.Remove(tmp))
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	if err := root.Rename(tmp, c.name); err != nil {
		return errors.Join(err, root.Remove(tmp))
	}
	return nil
}

func agyRemoveJSONCache(data []byte, id string, last bool) ([]byte, bool, error) {
	var cache map[string]json.RawMessage
	if err := json.Unmarshal(data, &cache); err != nil {
		return nil, false, err
	}
	changed := false
	if last {
		for key, raw := range cache {
			var session string
			if json.Unmarshal(raw, &session) == nil && session == id {
				delete(cache, key)
				changed = true
			}
		}
	} else {
		_, changed = cache[id]
		delete(cache, id)
		if raw, ok := cache["conversations"]; ok {
			var conversations map[string]json.RawMessage
			if err := json.Unmarshal(raw, &conversations); err != nil {
				return nil, false, err
			}
			if _, ok := conversations[id]; ok {
				delete(conversations, id)
				next, err := json.Marshal(conversations)
				if err != nil {
					return nil, false, err
				}
				cache["conversations"] = next
				changed = true
			}
		}
	}
	if !changed {
		return data, false, nil
	}
	next, err := json.Marshal(cache)
	return next, true, err
}

// The snapshot's first two fields are maps keyed by conversation ID.
// Copy the wire bytes of all fields that do not belong to the target.
func agyRemoveSummarySnapshot(data []byte, id string) ([]byte, bool, error) {
	var result []byte
	var changed bool
	for offset := 0; offset < len(data); {
		number, wire, value, n, err := agySnapshotField(data[offset:])
		if err != nil {
			return nil, false, err
		}
		if wire == 2 && (number == 1 || number == 2) {
			key, err := agySnapshotKey(value)
			if err != nil {
				return nil, false, err
			}
			if bytes.Equal(key, []byte(id)) {
				if !changed {
					result = append(result, data[:offset]...)
				}
				changed = true
				offset += n
				continue
			}
		}
		if changed {
			result = append(result, data[offset:offset+n]...)
		}
		offset += n
	}
	if !changed {
		return data, false, nil
	}
	return result, true, nil
}

func agySnapshotKey(entry []byte) ([]byte, error) {
	var key []byte
	for len(entry) > 0 {
		number, wire, value, size, err := agySnapshotField(entry)
		if err != nil {
			return nil, err
		}
		if number == 1 && wire == 2 {
			key = value
		}
		entry = entry[size:]
	}
	return key, nil
}

var errAgySnapshotFormat = errors.New("摘要快照格式与预期不同")

func agySnapshotField(data []byte) (number, wire uint64, value []byte, size int, err error) {
	tag, head := binary.Uvarint(data)
	if head <= 0 || tag>>3 == 0 {
		return 0, 0, nil, 0, errAgySnapshotFormat
	}
	number, wire = tag>>3, tag&7
	body := data[head:]
	switch wire {
	case 0:
		_, size = binary.Uvarint(body)
		if size <= 0 {
			return 0, 0, nil, 0, errAgySnapshotFormat
		}
	case 1:
		size = 8
	case 2:
		length, n := binary.Uvarint(body)
		if n <= 0 || length > uint64(len(body)-n) {
			return 0, 0, nil, 0, errAgySnapshotFormat
		}
		size, value = n+int(length), body[n:n+int(length)]
	case 5:
		size = 4
	default:
		return 0, 0, nil, 0, errAgySnapshotFormat
	}
	if size > len(body) {
		return 0, 0, nil, 0, errAgySnapshotFormat
	}
	return number, wire, value, head + size, nil
}
