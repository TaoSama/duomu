package duomu

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

type leaderSummaryItem struct {
	Type    string `json:"type"`
	Index   *int   `json:"index"`
	Phase   *int   `json:"phaseIndex"`
	Attempt int    `json:"attempt"`
	Agent   string `json:"agentId"`
	State   string `json:"state"`
}

type leaderSummary struct {
	ID, State string
	Items     []leaderSummaryItem
}

func readLeaderSummary(root *os.Root, path string) (leaderSummary, error) {
	var out leaderSummary
	info, err := root.Stat(path)
	if err != nil {
		return out, err
	}
	if !info.Mode().IsRegular() || info.Size() > leaderSummaryLimit {
		return out, errLeaderSummary
	}
	f, err := root.Open(path)
	if err != nil {
		return out, err
	}
	defer f.Close()
	limit := &io.LimitedReader{R: f, N: leaderSummaryLimit + 1}
	p := leaderSummaryReader{bufio.NewReader(limit)}
	err = p.container('{', '}', func() error {
		key, err := p.key()
		if err != nil {
			return err
		}
		switch key {
		case "runId":
			return p.decode(&out.ID)
		case "status":
			return p.decode(&out.State)
		case "workflowProgress":
			out.Items = nil
			return p.container('[', ']', func() error {
				if len(out.Items) >= leaderMaxAttempts*2 {
					return errLeaderSummary
				}
				item, err := p.item()
				if err == nil {
					out.Items = append(out.Items, item)
				}
				return err
			})
		default:
			return p.skip(0)
		}
	})
	if err != nil {
		return out, err
	}
	if _, err := p.peek(); err != io.EOF || limit.N <= 0 {
		return out, errLeaderSummary
	}
	return out, nil
}

var errLeaderSummary = fmt.Errorf("invalid or oversized workflow summary")

// Decoder.Token retains the full contents of a string. Scan ignored values
// directly so large native script, log, and result fields never accumulate.
type leaderSummaryReader struct{ *bufio.Reader }

func (p leaderSummaryReader) peek() (byte, error) {
	for {
		b, err := p.ReadByte()
		if err != nil {
			return 0, err
		}
		if !strings.ContainsRune(" \r\n\t", rune(b)) {
			return b, p.UnreadByte()
		}
	}
}

func (p leaderSummaryReader) take(want byte) error {
	if b, err := p.peek(); err != nil || b != want {
		return errLeaderSummary
	}
	_, err := p.ReadByte()
	return err
}

func (p leaderSummaryReader) container(start, end byte, next func() error) error {
	if err := p.take(start); err != nil {
		return err
	}
	if b, err := p.peek(); err == nil && b == end {
		return p.take(end)
	}
	for {
		if err := next(); err != nil {
			return err
		}
		if b, err := p.peek(); err == nil && b == end {
			return p.take(end)
		}
		if err := p.take(','); err != nil {
			return err
		}
	}
}

func (p leaderSummaryReader) key() (string, error) {
	var key string
	if err := p.decode(&key); err != nil {
		return "", err
	}
	return key, p.take(':')
}

func (p leaderSummaryReader) item() (leaderSummaryItem, error) {
	var item leaderSummaryItem
	err := p.container('{', '}', func() error {
		key, err := p.key()
		if err != nil {
			return err
		}
		switch key {
		case "type":
			return p.decode(&item.Type)
		case "index":
			return p.decode(&item.Index)
		case "phaseIndex":
			return p.decode(&item.Phase)
		case "attempt":
			return p.decode(&item.Attempt)
		case "agentId":
			return p.decode(&item.Agent)
		case "state":
			return p.decode(&item.State)
		default:
			return p.skip(0)
		}
	})
	return item, err
}

// The fields we keep are small scalars: bound the input before handing it to
// json.Decoder. The same scanner streams skipped scalar strings without storage.
func (p leaderSummaryReader) decode(out any) error {
	var data bytes.Buffer
	err := p.scalar(func(b byte) error {
		if data.Len() == 1024 {
			return errLeaderSummary
		}
		return data.WriteByte(b)
	})
	if err != nil {
		return err
	}
	return json.NewDecoder(&data).Decode(out)
}

func (p leaderSummaryReader) skip(depth int) error {
	if depth > 128 {
		return errLeaderSummary
	}
	b, err := p.peek()
	if err != nil {
		return err
	}
	switch b {
	case '{':
		return p.container('{', '}', func() error {
			if b, err := p.peek(); err != nil || b != '"' {
				return errLeaderSummary
			}
			if err := p.scalar(nil); err != nil {
				return err
			}
			if err := p.take(':'); err != nil {
				return err
			}
			return p.skip(depth + 1)
		})
	case '[':
		return p.container('[', ']', func() error { return p.skip(depth + 1) })
	default:
		return p.scalar(nil)
	}
}

func (p leaderSummaryReader) scalar(keep func(byte) error) error {
	first, err := p.peek()
	if err != nil {
		return err
	}
	if first != '"' {
		var data [128]byte
		n := 0
		for {
			b, err := p.ReadByte()
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			if strings.ContainsRune(",]}: \r\n\t", rune(b)) {
				if err := p.UnreadByte(); err != nil {
					return err
				}
				break
			}
			if n == len(data) {
				return errLeaderSummary
			}
			data[n] = b
			n++
		}
		if !json.Valid(data[:n]) {
			return errLeaderSummary
		}
		if keep != nil {
			for _, b := range data[:n] {
				if err := keep(b); err != nil {
					return err
				}
			}
		}
		return nil
	}
	escaped := false
	for i := 0; ; i++ {
		b, err := p.ReadByte()
		if err != nil || b < 0x20 {
			return errLeaderSummary
		}
		if keep != nil {
			if err := keep(b); err != nil {
				return err
			}
		}
		if escaped {
			if !strings.ContainsRune(`"\/bfnrtu`, rune(b)) {
				return errLeaderSummary
			}
			escaped = false
			continue
		}
		if b == '"' && i != 0 {
			return nil
		}
		escaped = b == '\\'
	}
}
