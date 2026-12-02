package oauth

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"sort"
	"sync"

	"github.com/trimble-oss/tierceron-core/v2/buildopts/memprotectopts"
)

type lockedForm struct {
	mu         sync.Mutex
	allocation []byte
	data       []byte
}

func newLockedForm(values url.Values) (*lockedForm, error) {
	size := 1
	keys := make([]string, 0, len(values))
	for key, entries := range values {
		keys = append(keys, key)
		for _, value := range entries {
			remaining := int(^uint(0)>>1) - size
			if remaining < 2 || len(key) > (remaining-2)/3 || len(value) > (remaining-2)/3-len(key) {
				return nil, errors.New("OAuth form is too large")
			}
			size += 3*(len(key)+len(value)) + 2
		}
	}
	sort.Strings(keys)
	allocation, err := memprotectopts.LockedAlloc(size)
	if err != nil {
		return nil, err
	}
	data := allocation[:0]
	for _, key := range keys {
		for _, value := range values[key] {
			if len(data) > 0 {
				data = append(data, '&')
			}
			data = appendFormEscape(data, key)
			data = append(data, '=')
			data = appendFormEscape(data, value)
		}
	}
	return &lockedForm{allocation: allocation, data: data}, nil
}

func appendFormEscape(dst []byte, value string) []byte {
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(value); i++ {
		c := value[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			dst = append(dst, c)
		case c == ' ':
			dst = append(dst, '+')
		default:
			dst = append(dst, '%', hex[c>>4], hex[c&15])
		}
	}
	return dst
}

func (f *lockedForm) reader() (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.allocation == nil {
		return nil, io.ErrClosedPipe
	}
	return &lockedFormReader{form: f, reader: bytes.NewReader(f.data)}, nil
}

func (f *lockedForm) release() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	allocation := f.allocation
	f.allocation = nil
	f.data = nil
	return memprotectopts.LockedFree(allocation)
}

type lockedFormReader struct {
	form   *lockedForm
	reader *bytes.Reader
}

func (r *lockedFormReader) Read(p []byte) (int, error) {
	r.form.mu.Lock()
	defer r.form.mu.Unlock()
	if r.form.allocation == nil {
		return 0, io.ErrClosedPipe
	}
	return r.reader.Read(p)
}

func (r *lockedFormReader) Close() error { return nil }
