package pypi

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/zystem/godepot/internal/auth"
	"github.com/zystem/godepot/internal/format"
)

// The limits of an upload (docs/spec.md, F5).
const (
	MaxUpload   = 1 << 30 // the whole request
	maxField    = 64 << 10
	maxFields   = 128
	maxMetadata = 10 << 20
	maxEntries  = 50000
)

// upload takes a distribution as `twine upload` sends it: a POST of a form (multipart/form-data) whose fields name the project and the version and whose part "content" is the file. The file is
// ingested as it comes; the fields are read before it by every client that exists, and after it too, since the whole form is read before anything is committed.
func (p *PyPI) upload(w http.ResponseWriter, r *http.Request, q format.Request) {
	if q.Principal.Anonymous() {
		q.Authorize(w, auth.Write, "legacy/") // 401, before the form is looked at
		return
	}
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		reply(w, http.StatusBadRequest, "an upload is a form: multipart/form-data")
		return
	}
	ctx := r.Context()
	body := http.MaxBytesReader(w, r.Body, MaxUpload)
	f, ok := p.readForm(w, ctx, q, newMultipart(body, params["boundary"]))
	if !ok {
		return
	}
	bad := func(msg string) {
		f.abandon(ctx, p)
		reply(w, http.StatusBadRequest, msg)
	}
	if msg := checkForm(f); msg != "" {
		bad(msg)
		return
	}
	props := formProps(f)
	var metadata []byte
	if f.fi.wheel {
		md, msg := wheelProps(r, p, f, props)
		if msg != "" {
			bad(msg)
			return
		}
		metadata = md
	}
	p.finishUpload(w, ctx, q, f, metadata, props)
}

// uploadForm is what is read of the form of an upload: its fields, and the file that was ingested (its name, its parts, its address, the upload that holds its bytes).
type uploadForm struct {
	fields map[string]string
	fi     file
	path   string
	up     *upload
}

// abandon gives up the upload of the file, if there is one.
func (f *uploadForm) abandon(ctx context.Context, p *PyPI) {
	if f.up != nil {
		_ = p.Blobs.Abandon(ctx, f.up.u)
	}
}

// readForm reads the whole form: the file is ingested as it comes, the fields are kept. It answers and says false when the form cannot be taken.
func (p *PyPI) readForm(w http.ResponseWriter, ctx context.Context, q format.Request, mr *multipart.Reader) (*uploadForm, bool) {
	f := &uploadForm{fields: map[string]string{}}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			f.abandon(ctx, p)
			if strings.Contains(err.Error(), "too large") {
				reply(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("an upload is at most %d bytes", MaxUpload))
				return nil, false
			}
			reply(w, http.StatusBadRequest, "the form could not be read")
			return nil, false
		}
		if part.FormName() == "content" && part.FileName() != "" {
			if !p.formFile(w, ctx, q, f, part) {
				return nil, false
			}
			continue
		}
		if !p.formField(w, ctx, f, part) {
			return nil, false
		}
	}
	if f.up == nil {
		reply(w, http.StatusBadRequest, "no file: the part \"content\" is the file")
		return nil, false
	}
	return f, true
}

// formFile takes the part "content": the file name is checked, the account must be allowed to write the file, and the bytes are ingested. It answers and says false when it cannot.
func (p *PyPI) formFile(w http.ResponseWriter, ctx context.Context, q format.Request, f *uploadForm, part *multipart.Part) bool {
	if f.up != nil {
		f.abandon(ctx, p)
		reply(w, http.StatusBadRequest, "one file to an upload")
		return false
	}
	filename := part.FileName()
	var ok bool
	if f.fi, ok = parseFilename(filename); !ok {
		reply(w, http.StatusBadRequest, "the file name is not that of a wheel (name-version-python-abi-platform.whl) or a source distribution (name-version.tar.gz or .zip)")
		return false
	}
	f.path = "files/" + f.fi.project + "/" + filename
	// The file is let in only when the account may write it: this is known before the first byte is read.
	if !q.Authorize(w, auth.Write, f.path) {
		return false
	}
	u, err := p.Blobs.Ingest(ctx, part, "")
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			reply(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("an upload is at most %d bytes", MaxUpload))
			return false
		}
		p.unavailable(w)
		return false
	}
	f.up = &upload{u: u}
	return true
}

// formField keeps one field of the form, within the limits of the number and the length of fields. It answers and says false when a limit is passed.
func (p *PyPI) formField(w http.ResponseWriter, ctx context.Context, f *uploadForm, part *multipart.Part) bool {
	if len(f.fields) >= maxFields {
		f.abandon(ctx, p)
		reply(w, http.StatusBadRequest, "too many fields")
		return false
	}
	b, _ := io.ReadAll(io.LimitReader(part, maxField+1))
	if len(b) > maxField {
		f.abandon(ctx, p)
		reply(w, http.StatusBadRequest, "a field is too long")
		return false
	}
	f.fields[part.FormName()] = string(b)
	return true
}

// checkForm says why the fields do not fit the file ("" when they do): the action, the name, the version and the digest.
func checkForm(f *uploadForm) string {
	fields, fi := f.fields, f.fi
	if a := fields[":action"]; a != "" && a != "file_upload" {
		return "the action " + a + " is not taken: only file_upload"
	}
	if n := fields["name"]; n == "" || normalize(n) != fi.project {
		return fmt.Sprintf("the name %q is not the project of the file name (%s)", fields["name"], fi.project)
	}
	if !sameVersion(fields["version"], fi.version) {
		return fmt.Sprintf("the version %q is not that of the file name (%s)", fields["version"], fi.version)
	}
	if d := strings.ToLower(fields["sha256_digest"]); d != "" && d != f.up.u.Digest {
		return "the sha256_digest is not that of the bytes"
	}
	return ""
}

// formProps are the properties that the file is kept with, from the form.
func formProps(f *uploadForm) map[string]string {
	props := map[string]string{"name": f.fi.project, "version": f.fi.version}
	if rp := f.fields["requires_python"]; rp != "" && len(rp) <= 256 {
		props["requires_python"] = rp
	}
	return props
}

// wheelProps reads the METADATA of a wheel, checks that it names the file, and takes its requires-python into props. msg is the reason when it cannot be taken.
func wheelProps(r *http.Request, p *PyPI, f *uploadForm, props map[string]string) (metadata []byte, msg string) {
	md, err := wheelMetadata(r, p, f.up.u.Digest, f.up.u.Size)
	if err != nil {
		return nil, err.Error()
	}
	h := parseHeaders(md)
	if normalize(h["name"]) != f.fi.project || !sameVersion(h["version"], f.fi.version) {
		return nil, fmt.Sprintf("the METADATA of the wheel names %q %q, the file name %q %q", h["name"], h["version"], f.fi.project, f.fi.version)
	}
	if rp := h["requires-python"]; rp != "" && len(rp) <= 256 {
		props["requires_python"] = rp
	}
	return md, ""
}

// finishUpload keeps the file, and the METADATA of a wheel next to it. The same bytes again is fine and changes nothing; other bytes under a file name are refused (docs/spec.md, R4): the hash in a
// lock file must stay true.
func (p *PyPI) finishUpload(w http.ResponseWriter, ctx context.Context, q format.Request, f *uploadForm, metadata []byte, props map[string]string) {
	if have, found, err := p.Lookup(ctx, q.Repo.Name, f.path); err != nil {
		f.abandon(ctx, p)
		p.unavailable(w)
		return
	} else if found {
		f.abandon(ctx, p)
		if have == f.up.u.Digest {
			reply(w, http.StatusOK, "the file is there with these bytes")
		} else {
			reply(w, http.StatusConflict, "this file name is taken by other bytes; a file is not overwritten: publish a new version")
		}
		return
	}
	if metadata != nil && !p.putMetadata(ctx, q, f.path+".metadata", metadata) {
		f.abandon(ctx, p)
		p.unavailable(w)
		return
	}
	p.Commit(w, ctx, q, f.path, f.up.u, "application/octet-stream", propsJSON(props))
}

// putMetadata keeps the METADATA of a wheel as a file of its own. It says false when it could not.
func (p *PyPI) putMetadata(ctx context.Context, q format.Request, path string, metadata []byte) bool {
	in, err := p.Blobs.Ingest(ctx, bytes.NewReader(metadata), "")
	if err != nil {
		return false
	}
	qq := &quiet{h: http.Header{}, code: 200}
	p.Commit(qq, ctx, q, path, in, "text/plain; charset=utf-8", "{}")
	return qq.code < 500
}

// propsJSON writes the properties as a JSON object, the keys in the same order always.
func propsJSON(props map[string]string) string {
	pj := "{"
	first := true
	for _, k := range []string{"name", "version", "requires_python"} {
		if v, ok := props[k]; ok {
			if !first {
				pj += ","
			}
			first = false
			pj += fmt.Sprintf("%q:%q", k, v)
		}
	}
	return pj + "}"
}

// sameVersion compares the version of a form or a METADATA with that of a file name: a file name has "_" where a version may have "-", and case does not matter.
func sameVersion(a, b string) bool {
	n := func(s string) string { return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "-")) }
	return a != "" && n(a) == n(b)
}

// wheelMetadata reads the METADATA of a wheel where the wheel is kept (never unpacked): the file "<name>-<version>.dist-info/METADATA".
func wheelMetadata(r *http.Request, p *PyPI, digest string, size int64) ([]byte, error) {
	zr, err := zip.NewReader(format.BlobReaderAt{Ctx: r.Context(), L: p.Blobs, Digest: digest}, size)
	if err != nil {
		return nil, errors.New("the wheel is not a zip")
	}
	return readWheelMetadata(zr)
}

// readWheelMetadata reads the METADATA of a wheel that was opened.
func readWheelMetadata(zr *zip.Reader) ([]byte, error) {
	if len(zr.File) > maxEntries {
		return nil, fmt.Errorf("the wheel has more than %d files", maxEntries)
	}
	md, err := findMetadata(zr.File)
	if err != nil {
		return nil, err
	}
	if md.UncompressedSize64 > maxMetadata {
		return nil, errors.New("the METADATA is too large")
	}
	rc, err := md.Open()
	if err != nil {
		return nil, errors.New("the METADATA cannot be read")
	}
	defer func() { _ = rc.Close() }() // read side: a failed close loses nothing
	b, err := io.ReadAll(io.LimitReader(rc, maxMetadata+1))
	if err != nil || len(b) > maxMetadata {
		return nil, errors.New("the METADATA cannot be read")
	}
	return b, nil
}

// findMetadata checks the names of the files of a wheel and returns the one METADATA.
func findMetadata(files []*zip.File) (*zip.File, error) {
	var md *zip.File
	for _, f := range files {
		if strings.Contains(f.Name, "..") || strings.HasPrefix(f.Name, "/") || strings.Contains(f.Name, "\\") {
			return nil, fmt.Errorf("the name %q is not allowed in a wheel", f.Name)
		}
		if dir, name, ok := strings.Cut(f.Name, "/"); ok && name == "METADATA" && strings.HasSuffix(dir, ".dist-info") {
			if md != nil {
				return nil, errors.New("the wheel has more than one METADATA")
			}
			md = f
		}
	}
	if md == nil {
		return nil, errors.New("the wheel has no <name>-<version>.dist-info/METADATA")
	}
	return md, nil
}

// parseHeaders reads the headers of a METADATA (RFC 822 style) up to the first blank line: the first value of each, keys in lower case.
func parseHeaders(b []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			k = strings.ToLower(strings.TrimSpace(k))
			if _, seen := out[k]; !seen {
				out[k] = strings.TrimSpace(v)
			}
		}
	}
	return out
}
