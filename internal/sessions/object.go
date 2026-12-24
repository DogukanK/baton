package sessions

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/DogukanK/baton/internal/fsx"
)

// object is a JSON object that keeps its keys in order, and the values nobody changes as they are.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

// parseObject is empty with ok false when b isn't a JSON object.
func parseObject(b []byte) (o object, ok bool) {
	o.vals = map[string]json.RawMessage{}
	if !json.Valid(b) || !bytes.HasPrefix(bytes.TrimSpace(b), []byte("{")) {
		return o, false
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.Token() // the opening brace. Nothing here can fail: b is valid
	for dec.More() {
		k, _ := dec.Token()
		var v json.RawMessage
		dec.Decode(&v)
		o.set(k.(string), v)
	}
	return o, true
}

func (o *object) set(k string, v json.RawMessage) {
	if _, ok := o.vals[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) del(k string) {
	if _, ok := o.vals[k]; ok {
		delete(o.vals, k)
		o.keys = slices.DeleteFunc(o.keys, func(x string) bool { return x == k })
	}
}

// child is a copy of the object under k, empty when there is none. set puts it back.
func (o *object) child(k string) object {
	c, _ := parseObject(o.vals[k])
	return c
}

func (o *object) raw() json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		enc.Encode(k) // a string: cannot fail
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')
	return b.Bytes()
}

// readObject reads the object in the file at path. A missing file is an empty object.
func readObject(path string) (o object, exists bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		o, _ = parseObject([]byte("{}"))
		return o, false, nil
	}
	if err != nil {
		return o, true, err
	}
	if o, ok := parseObject(b); ok {
		return o, true, nil
	}
	return o, true, errors.New(filepath.Base(path) + " isn't a JSON object")
}

// write replaces the file at path, which keeps its mode, with o.
func (o *object) write(path, indent string) error {
	perm := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		perm = fi.Mode().Perm()
	}
	var b bytes.Buffer
	if err := json.Indent(&b, o.raw(), "", indent); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, b.Bytes(), perm)
}
