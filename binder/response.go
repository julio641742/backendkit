package binder

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"reflect"
	"strconv"
)

// Result lets a handler choose the success status; return it as a *Result. Status must be a 2xx, or 0
// for the default; anything else is answered with a 500, as is a 204 that
// carries a Body. A nil Body sends the status with no body. The default status
// is 200, or 204 when Body is nil; an explicit 200 is always sent as is.
type Result struct {
	Status int
	Body   any
}

// Created answers with 201 and body as JSON.
func Created(body any) *Result { return &Result{Status: http.StatusCreated, Body: body} }

// Stream sends raw bytes instead of JSON, such as a file download; return it
// as a *Stream. Body is copied to the client after the handler returns and
// then closed when it is an io.Closer, so the handler must not close it
// itself. Status must be a 2xx other than 204, or 0 for 200. ContentType
// defaults to application/octet-stream. Length sets Content-Length when
// positive; otherwise the body is sent chunked. Header is added to the
// response.
//
//	obj, err := s3client.GetObject(ctx, in)
//	if err != nil {
//		return nil, err
//	}
//	return &binder.Stream{
//		ContentType: aws.ToString(obj.ContentType),
//		Length:      aws.ToInt64(obj.ContentLength),
//		Header:      http.Header{"Content-Disposition": {binder.Attachment(name)}},
//		Body:        obj.Body,
//	}, nil
//
// Once the first byte is sent the status can no longer change, so a read
// error midway only cuts the response short and is reported like a 5xx.
type Stream struct {
	Status      int
	ContentType string
	Length      int64
	Header      http.Header
	Body        io.Reader
}

// close closes Body when it is an io.Closer.
func (s *Stream) close() {
	if c, ok := s.Body.(io.Closer); ok {
		_ = c.Close()
	}
}

// Attachment returns a Content-Disposition value that makes browsers save the
// response as filename, encoded per RFC 6266 so any name is safe.
func Attachment(filename string) string {
	if v := mime.FormatMediaType("attachment", map[string]string{"filename": filename}); v != "" {
		return v
	}
	return "attachment"
}

// writeStream sends a *Stream and closes its Body.
func (b *Binder) writeStream(w http.ResponseWriter, r *http.Request, s *Stream) {
	defer s.close()

	status := s.Status
	if status == 0 {
		status = http.StatusOK
	}
	if status < 200 || status > 299 || status == http.StatusNoContent {
		b.handleError(w, r, fmt.Errorf("binder: stream status %d is not a 2xx that carries a body", status))
		return
	}
	if s.Body == nil {
		b.handleError(w, r, errors.New("binder: stream has no Body"))
		return
	}

	h := w.Header()
	for k, vs := range s.Header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	ct := s.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	h.Set("Content-Type", ct)
	h.Set("X-Content-Type-Options", "nosniff")
	if s.Length > 0 {
		h.Set("Content-Length", strconv.FormatInt(s.Length, 10))
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, s.Body); err != nil {
		b.onError(r, fmt.Errorf("binder: streaming result: %w", err))
	}
}

// writeResult sends what the handler returned. The body is marshalled before
// any header goes out, so an encoding failure still becomes a clean 500 rather
// than a truncated 2xx.
func (b *Binder) writeResult(w http.ResponseWriter, r *http.Request, v any) {
	if s, ok := v.(*Stream); ok && s != nil {
		b.writeStream(w, r, s)
		return
	}
	status, body := 0, v
	if res, ok := v.(*Result); ok && res != nil {
		status, body = res.Status, res.Body
	}
	if status == 0 {
		status = http.StatusOK
		if isNil(body) {
			status = http.StatusNoContent
		}
	}
	if status < 200 || status > 299 {
		b.handleError(w, r, fmt.Errorf("binder: result status %d is not a 2xx", status))
		return
	}

	if isNil(body) {
		w.WriteHeader(status)
		return
	}
	if status == http.StatusNoContent {
		b.handleError(w, r, errors.New("binder: a 204 result cannot carry a body"))
		return
	}

	data, err := json.Marshal(body)
	if err != nil {
		b.handleError(w, r, fmt.Errorf("binder: encoding result: %w", err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

// isNil also catches typed nil pointers: (*User)(nil) in an interface is
// non-nil and would otherwise be sent as a 200 "null". Nil slices and maps are
// left alone, since they encode as [] and {}.
func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}
