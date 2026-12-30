package snapdelta

import (
	"bytes"
	"errors"
	"io"
	"math/rand"
	"testing"
	"testing/iotest"
)

func noise(seed int64, size int) []byte {
	b := make([]byte, size)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

func delta(t *testing.T, old, cur []byte) []byte {
	t.Helper()
	var w bytes.Buffer
	if err := Write(&w, bytes.NewReader(old), bytes.NewReader(cur), int64(len(old)), int64(len(cur))); err != nil {
		t.Fatal(err)
	}
	return w.Bytes()
}

func apply(diff, old []byte) ([]byte, error) {
	return io.ReadAll(NewReader(bytes.NewReader(diff), bytes.NewReader(old)))
}

func TestDifferenceIsSmallAndExact(t *testing.T) {
	old := noise(1, 12<<20)
	changed := bytes.Clone(old)
	for i := 0; i < len(changed); i += 100_000 {
		changed[i]++
	}
	for name, c := range map[string]struct {
		old, cur []byte
		most     int
	}{
		"same":             {old, old, 20_000},
		"small changes":    {old, changed, 60_000},
		"grown in front":   {old, append(noise(2, 5<<20), old...), 5<<20 + 400_000},
		"moved and shrunk": {old, append(bytes.Clone(old[8<<20:]), old[:3<<20]...), 700_000},
		"nothing alike":    {old, noise(3, 3<<20+17), 3<<20 + 10_000},
		"from nothing":     {nil, old[:5000], 6000},
		"to nothing":       {old, nil, 100},
		"tiny":             {[]byte("abc"), []byte("abd"), 100},
	} {
		t.Run(name, func(t *testing.T) {
			d := delta(t, c.old, c.cur)
			got, err := apply(d, c.old)
			if err != nil || !bytes.Equal(got, c.cur) {
				t.Fatalf("comes back differently: %d of %d bytes, %v", len(got), len(c.cur), err)
			}
			if len(d) > c.most {
				t.Errorf("%d bytes, want at most %d", len(d), c.most)
			}
		})
	}
}

func TestDamagedDifference(t *testing.T) {
	old := noise(1, 3<<20)
	cur := append(noise(2, 5000), old...)
	d := delta(t, old, cur)
	for n := range len(d) {
		if n > 100 && n < len(d)-100 && n%997 != 0 {
			continue
		}
		if _, err := apply(d[:n], old); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Fatalf("cut at %d of %d: %v", n, len(d), err)
		}
		bad := bytes.Clone(d)
		bad[n] ^= 0x55
		if _, err := apply(bad, old); n < len(magic) && !errors.Is(err, ErrCorrupt) {
			t.Fatalf("other format: %v", err)
		}
	}
	if got, err := apply(d, old[:1<<20]); !errors.Is(err, ErrCorrupt) {
		t.Errorf("shorter old file: %d bytes, %v", len(got), err)
	}
	if got, err := apply(d, noise(9, len(old))); err == nil && bytes.Equal(got, cur) {
		t.Error("the old file does not matter")
	}
	lost := errors.New("connection lost")
	_, err := io.ReadAll(NewReader(io.MultiReader(bytes.NewReader(d[:len(d)/2]), iotest.ErrReader(lost)), bytes.NewReader(old)))
	if !errors.Is(err, lost) {
		t.Errorf("lost connection: %v", err)
	}
}

func FuzzReader(f *testing.F) {
	old := noise(1, 300_000)
	var w bytes.Buffer
	if err := Write(&w, bytes.NewReader(old), bytes.NewReader(old[5000:]), int64(len(old)), int64(len(old)-5000)); err != nil {
		f.Fatal(err)
	}
	f.Add(w.Bytes())
	f.Fuzz(func(t *testing.T, d []byte) {
		if n, err := io.Copy(io.Discard, NewReader(bytes.NewReader(d), bytes.NewReader(old))); err == nil && n > int64(len(d))*pieceSize {
			t.Errorf("%d bytes from %d", n, len(d))
		}
	})
}
