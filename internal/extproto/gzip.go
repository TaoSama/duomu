package extproto

import (
	"bytes"
	"compress/gzip"
	"io"
)

const (
	gzipLeast = 4 << 10 // a shorter answer fits in the first packets anyway
	gzipMost  = 4 << 20 // before compression, on both sides
)

// Compressed returns an answer whose Result travels as ResultGzip, for a
// receiver that said it reads that. Anything else, and an answer that would
// not get smaller, comes back as it is.
func (f Frame) Compressed() Frame {
	if f.ID == "" || f.Method != "" || len(f.Result) < gzipLeast || len(f.Result) > gzipMost {
		return f
	}
	var b bytes.Buffer
	z, err := gzip.NewWriterLevel(&b, gzip.BestSpeed)
	if err != nil {
		return f
	}
	if _, err := z.Write(f.Result); err != nil {
		return f
	}
	if err := z.Close(); err != nil || b.Len()*4/3 >= len(f.Result) { // base64 on the wire
		return f
	}
	f.Result, f.ResultGzip = nil, b.Bytes()
	return f
}

// expanded undoes Compressed. An answer that cannot be read is a failed one.
func (f Frame) expanded() Frame {
	if len(f.ResultGzip) == 0 {
		return f
	}
	packed := f.ResultGzip
	f.ResultGzip = nil
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		f.Error = Errorf(ErrInternal, "compressed answer: %v", err)
		return f
	}
	res, err := io.ReadAll(io.LimitReader(z, gzipMost+1))
	switch {
	case err != nil:
		f.Error = Errorf(ErrInternal, "compressed answer: %v", err)
	case len(res) > gzipMost:
		f.Error = Errorf(ErrInternal, "compressed answer over %d MB", gzipMost>>20)
	default:
		f.Result = res
	}
	return f
}
