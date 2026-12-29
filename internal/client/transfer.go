package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vdsbridge/internal/proto"
	"vdsbridge/internal/zipx"
)

// Progress is called after every chunk with bytes done and the total (-1 if unknown).
type Progress func(done, total int64)

type TransferOpts struct {
	Overwrite bool
	Progress  Progress
	ChunkSize int64 // upload chunk, default 8 MiB
	NoVerify  bool  // download: skip the SHA-256 comparison with the VDS
}

type TransferResult struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256,omitempty"`
	Files   int    `json:"files,omitempty"`
	Resumed int64  `json:"resumed_from,omitempty"`
	IsDir   bool   `json:"is_dir,omitempty"`
}

const (
	defaultChunk = 8 << 20
	maxRetries   = 4
)

func hashFile(f *os.File) (string, int64, error) {
	h := sha256.New()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

func retryable(err error) bool {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.Code == "transport" || ae.Code == "interrupted" || ae.Status >= 500 && ae.Status != 501
	}
	return true // raw io errors while streaming
}

// Upload sends a file or a directory to the VDS. Files are sent in chunks and an
// interrupted transfer continues from the partial file on the VDS; the final SHA-256 is
// verified there. Directories travel as a zip and are extracted on the VDS.
func (c *Client) Upload(ctx context.Context, local, remote string, o TransferOpts) (TransferResult, error) {
	var res TransferResult
	fi, err := os.Stat(local)
	if err != nil {
		return res, fmt.Errorf("yerel yol okunamadı: %w", err)
	}
	extract := false
	src := local
	if fi.IsDir() {
		tmp, err := os.CreateTemp("", "vdsbridge-up-*.zip")
		if err != nil {
			return res, err
		}
		defer os.Remove(tmp.Name())
		if err := zipx.WriteZip(tmp, local); err != nil {
			tmp.Close()
			return res, fmt.Errorf("klasör sıkıştırılamadı: %w", err)
		}
		tmp.Close()
		src, extract = tmp.Name(), true
	}
	f, err := os.Open(src)
	if err != nil {
		return res, err
	}
	defer f.Close()
	sum, total, err := hashFile(f)
	if err != nil {
		return res, err
	}
	chunk := o.ChunkSize
	if chunk <= 0 {
		chunk = defaultChunk
	}

	offset := int64(0)
	if total > 0 {
		if st, err := c.FsStat(ctx, remote+".vdspart"); err == nil && st.Exists && st.Size > 0 && st.Size < total {
			offset = st.Size
			res.Resumed = offset
		}
	}
	mtime := ""
	if !extract {
		mtime = strconv.FormatInt(fi.ModTime().Unix(), 10)
	}
	zeroRetried := false
	failures := 0
	for {
		n := total - offset
		if n > chunk {
			n = chunk
		}
		q := []string{"path", remote, "offset", strconv.FormatInt(offset, 10)}
		if o.Overwrite {
			q = append(q, "overwrite", "1")
		}
		if extract {
			q = append(q, "extract", "1")
		}
		hdr := map[string]string{"X-Total-Size": strconv.FormatInt(total, 10), "X-Sha256": sum, "Content-Type": "application/octet-stream"}
		if mtime != "" {
			hdr["X-Mtime"] = mtime
		}
		var body io.Reader = http.NoBody
		if n > 0 {
			body = io.NewSectionReader(f, offset, n)
		}
		r, err := http.NewRequestWithContext(ctx, "PUT", "https://vds"+query("/v1/fs/upload", q...), body)
		if err != nil {
			return res, err
		}
		r.ContentLength = n
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		resp, err := c.send(r)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if IsCode(err, CodeAppClosed) {
				return res, err // the app is closed: trying again is pointless, and not wanted
			}
			failures++
			if failures > maxRetries {
				return res, err
			}
			time.Sleep(time.Duration(failures) * 700 * time.Millisecond)
			// re-sync with what the VDS actually received
			if st, serr := c.FsStat(ctx, remote+".vdspart"); serr == nil && st.Exists && st.Size < total {
				offset = st.Size
			} else if serr == nil && !st.Exists {
				offset = 0
			}
			continue
		}
		if resp.StatusCode >= 300 {
			perr := decodeErr(resp)
			partSize := resp.Header.Get("X-Part-Size")
			resp.Body.Close()
			switch {
			case IsCode(perr, "offset_mismatch") && partSize != "":
				failures++
				if failures > maxRetries {
					return res, perr
				}
				offset, _ = strconv.ParseInt(partSize, 10, 64)
				continue
			case IsCode(perr, "hash_mismatch") && !zeroRetried:
				zeroRetried, offset = true, 0
				res.Resumed = 0
				continue
			case retryable(perr) && failures < maxRetries && ctx.Err() == nil:
				failures++
				time.Sleep(time.Duration(failures) * 700 * time.Millisecond)
				continue
			}
			return res, perr
		}
		var ur proto.UploadResult
		derr := decodeJSON(resp, &ur)
		resp.Body.Close()
		if derr != nil {
			return res, derr
		}
		failures = 0
		offset = ur.Size
		if o.Progress != nil {
			o.Progress(offset, total)
		}
		if ur.Complete {
			res.Path, res.Size, res.SHA256, res.Files, res.IsDir = ur.Path, ur.Size, ur.SHA256, ur.Files, extract
			return res, nil
		}
		if n == 0 {
			return res, errors.New("yükleme ilerlemiyor")
		}
	}
}

func decodeJSON(resp *http.Response, v any) error {
	return jsonDecode(resp.Body, v)
}

func baseName(p string) string {
	p = strings.TrimRight(p, `\/`)
	if i := strings.LastIndexAny(p, `\/`); i >= 0 {
		p = p[i+1:]
	}
	p = strings.TrimSuffix(p, ":")
	if p == "" {
		p = "indirilen"
	}
	return p
}

// resolveLocalTarget decides where a downloaded item lands: an existing directory or a
// path ending in a separator receives the remote base name.
func resolveLocalTarget(local, remote string) string {
	if local == "" {
		return baseName(remote)
	}
	if strings.HasSuffix(local, `\`) || strings.HasSuffix(local, "/") {
		return filepath.Join(local, baseName(remote))
	}
	if st, err := os.Stat(local); err == nil && st.IsDir() {
		return filepath.Join(local, baseName(remote))
	}
	return local
}

// Download fetches a file (resumable, hash-verified) or a directory (zip, extracted locally).
func (c *Client) Download(ctx context.Context, remote, local string, o TransferOpts) (TransferResult, error) {
	var res TransferResult
	st, err := c.FsStat(ctx, remote)
	if err != nil {
		return res, err
	}
	if !st.Exists {
		return res, &APIError{Status: 404, Code: "not_found", Msg: "VDS'te bulunamadı: " + remote}
	}
	target := resolveLocalTarget(local, st.Path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return res, err
	}
	if st.Type == "dir" {
		return c.downloadDir(ctx, st.Path, target, o)
	}
	if _, err := os.Stat(target); err == nil && !o.Overwrite {
		return res, fmt.Errorf("yerel hedef zaten var (overwrite gerekir): %s", target)
	}
	return c.downloadFile(ctx, st, target, o, true)
}

func (c *Client) downloadFile(ctx context.Context, st proto.FileStat, target string, o TransferOpts, resume bool) (TransferResult, error) {
	var res TransferResult
	part := target + ".vdspart"
	offset := int64(0)
	if ps, err := os.Stat(part); resume && err == nil && ps.Size() < st.Size {
		offset = ps.Size()
		res.Resumed = offset
	}
	out, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return res, err
	}
	closed := false
	defer func() {
		if !closed {
			out.Close()
		}
	}()
	failures := 0
	for offset < st.Size || st.Size == 0 && offset == 0 && failures == 0 {
		hdr := map[string]string{}
		if offset > 0 {
			hdr["Range"] = fmt.Sprintf("bytes=%d-", offset)
		}
		resp, err := c.req(ctx, "GET", query("/v1/fs/download", "path", st.Path), nil, hdr)
		if err == nil && resp.StatusCode >= 300 {
			err = decodeErr(resp)
			if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				resp.Body.Close()
				break
			}
		}
		if err != nil {
			if resp != nil {
				resp.Body.Close()
			}
			failures++
			if failures > maxRetries || ctx.Err() != nil || !retryable(err) {
				return res, err
			}
			time.Sleep(time.Duration(failures) * 700 * time.Millisecond)
			continue
		}
		if resp.StatusCode == http.StatusOK && offset > 0 {
			offset = 0 // server ignored Range: start over
		}
		if _, err := out.Seek(offset, io.SeekStart); err != nil {
			resp.Body.Close()
			return res, err
		}
		if offset == 0 {
			_ = out.Truncate(0)
		}
		n, cerr := copyProgress(out, resp.Body, offset, st.Size, o.Progress)
		resp.Body.Close()
		offset += n
		if cerr != nil {
			failures++
			if failures > maxRetries || ctx.Err() != nil {
				return res, &APIError{Code: "transport", Msg: "indirme kesildi: " + cerr.Error()}
			}
			time.Sleep(time.Duration(failures) * 700 * time.Millisecond)
			continue
		}
		if st.Size == 0 {
			break
		}
	}
	if _, err := out.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	sum, size, err := hashFile(out)
	if err != nil {
		return res, err
	}
	if size != st.Size {
		return res, fmt.Errorf("indirilen boyut %d, beklenen %d (kısmi dosya korundu: %s)", size, st.Size, part)
	}
	if !o.NoVerify {
		hr, err := c.FsOp(ctx, proto.FsOpRequest{Op: "hash", Path: st.Path})
		if err != nil {
			return res, fmt.Errorf("VDS tarafı hash alınamadı: %w", err)
		}
		if !strings.EqualFold(hr.SHA256, sum) {
			out.Close()
			closed = true
			os.Remove(part)
			if res.Resumed > 0 {
				// the partial file we continued from was bad: start over once
				return c.downloadFile(ctx, st, target, o, false)
			}
			return res, fmt.Errorf("SHA-256 uyuşmuyor (VDS %s, yerel %s); kısmi dosya silindi, yeniden deneyin", hr.SHA256, sum)
		}
	}
	out.Close()
	closed = true
	if t, err := time.Parse(time.RFC3339, st.ModTime); err == nil {
		_ = os.Chtimes(part, t, t)
	}
	if err := os.Rename(part, target); err != nil {
		return res, err
	}
	res.Path, res.Size, res.SHA256 = target, size, sum
	return res, nil
}

func copyProgress(dst io.Writer, src io.Reader, start, total int64, p Progress) (int64, error) {
	buf := make([]byte, 256<<10)
	var n int64
	last := time.Now()
	for {
		r, err := src.Read(buf)
		if r > 0 {
			if _, werr := dst.Write(buf[:r]); werr != nil {
				return n, werr
			}
			n += int64(r)
			if p != nil && time.Since(last) > 200*time.Millisecond {
				p(start+n, total)
				last = time.Now()
			}
		}
		if err == io.EOF {
			if p != nil {
				p(start+n, total)
			}
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

func (c *Client) downloadDir(ctx context.Context, remote, target string, o TransferOpts) (TransferResult, error) {
	var res TransferResult
	tmp, err := os.CreateTemp("", "vdsbridge-down-*.zip")
	if err != nil {
		return res, err
	}
	defer os.Remove(tmp.Name())
	resp, err := c.req(ctx, "GET", query("/v1/fs/download", "path", remote), nil, nil)
	if err != nil {
		tmp.Close()
		return res, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		tmp.Close()
		return res, decodeErr(resp)
	}
	n, err := copyProgress(tmp, resp.Body, 0, -1, o.Progress)
	tmp.Close()
	if err != nil {
		return res, &APIError{Code: "transport", Msg: "klasör indirmesi kesildi: " + err.Error()}
	}
	cnt, err := zipx.ExtractZip(tmp.Name(), target, o.Overwrite)
	if err != nil {
		return res, err
	}
	res.Path, res.Size, res.Files, res.IsDir = target, n, cnt, true
	return res, nil
}
