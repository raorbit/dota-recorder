package bridge

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/raorbit/dota-recorder-go/internal/procs"
)

// maxStreamChunk caps one ranged response. A <video> seek asks for "bytes=N-", and answering that
// literally streams the rest of a multi-gigabyte file: Chromium reads enough to fill its buffer, stops
// reading and keeps the connection open, so rapid seeks use up its six connections per origin and
// playback freezes. A bounded response finishes at once and the browser asks for the next window.
const maxStreamChunk = 4 * 1024 * 1024

// streamFile serves path with HTTP Range support. The size and the bytes come from one open handle, so
// a file swept between the two can't produce a response that promised more than it delivers.
func streamFile(w http.ResponseWriter, r *http.Request, path string, maxChunk int64, log *slog.Logger) error {
	file, err := procs.OpenShared(path)
	if errors.Is(err, os.ErrNotExist) {
		return notFound("%s is gone", filepath.Base(path))
	}
	if err != nil {
		return err
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return err
	}
	size := info.Size()

	header := w.Header()
	header.Set("Accept-Ranges", "bytes")
	start, count := int64(0), size
	status := http.StatusOK

	if first, last, ok := parseRange(r.Header.Get("Range"), size); ok {
		if first >= size || first > last {
			header.Del("Accept-Ranges")
			header.Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return nil
		}
		last = min(last, first+maxChunk-1)
		start, count = first, last-first+1
		status = http.StatusPartialContent
		header.Set("Content-Range", "bytes "+strconv.FormatInt(first, 10)+"-"+strconv.FormatInt(last, 10)+"/"+strconv.FormatInt(size, 10))
	}

	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return err
	}
	header.Set("Content-Type", contentType(path))
	header.Set("Content-Length", strconv.FormatInt(count, 10))
	w.WriteHeader(status)

	copyBody(w, file, count, path, log)
	return nil
}

// copyBody writes the response body. The status line has gone by now, so a failure can only be logged.
// A client dropping the request is routine, because a <video> does it on every seek: stopping short of
// the promised Content-Length is what makes net/http close the connection instead of reusing it.
func copyBody(w io.Writer, file io.Reader, count int64, path string, log *slog.Logger) {
	buffer := make([]byte, 64*1024)
	remaining := count
	for remaining > 0 {
		read, readErr := file.Read(buffer[:min(int64(len(buffer)), remaining)])
		if read > 0 {
			if _, err := w.Write(buffer[:read]); err != nil {
				log.Debug("bridge: client left mid-stream", "file", path, "sent", count-remaining, "of", count, "err", err)
				return
			}
			remaining -= int64(read)
		}
		if readErr != nil {
			log.Warn("bridge: could not read a file while streaming it", "file", path, "err", readErr)
			return
		}
	}
}

// parseRange reads the first range of a Range header against a file of size bytes, returning inclusive
// positions. ok is false for no header and for a malformed one: lenient clients ignore a bad Range, so
// it's treated as absent and the whole file is served rather than failing the request. A range that
// parses but lies beyond the file comes back as first >= size for the caller to answer 416.
func parseRange(value string, size int64) (first, last int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(value), "bytes=")
	if !found {
		return 0, 0, false
	}
	spec, _, _ = strings.Cut(spec, ",")
	spec = strings.TrimSpace(spec)
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, false
	}

	if dash == 0 { // bytes=-N, the last N bytes
		suffix, err := strconv.ParseInt(spec[1:], 10, 64)
		if err != nil || suffix < 0 {
			return 0, 0, false
		}
		if suffix < size {
			return size - suffix, size - 1, true
		}
		return 0, size - 1, true
	}

	first, err := strconv.ParseInt(spec[:dash], 10, 64)
	if err != nil || first < 0 {
		return 0, 0, false
	}
	if spec[dash+1:] == "" { // bytes=N-
		return first, size - 1, true
	}
	last, err = strconv.ParseInt(spec[dash+1:], 10, 64)
	if err != nil || last < first {
		return 0, 0, false
	}
	return first, min(last, size-1), true
}

// contentType maps the containers the app records by hand, because the Windows registry's MIME
// associations vary from machine to machine.
func contentType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4":
		return "video/mp4"
	case ".mkv":
		return "video/x-matroska"
	case ".mov":
		return "video/quicktime"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	}
	return "application/octet-stream"
}
