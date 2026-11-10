package bridge

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func quietLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testBytes(n int) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(i % 251)
	}
	return data
}

func writeFile(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func tempFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	return writeFile(t, filepath.Join(t.TempDir(), name), data)
}

func stream(t *testing.T, path, rangeHeader string, maxChunk int64) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/stream", nil)
	if rangeHeader != "" {
		request.Header.Set("Range", rangeHeader)
	}
	recorder := httptest.NewRecorder()
	if err := streamFile(recorder, request, path, maxChunk, quietLog()); err != nil {
		t.Fatalf("streamFile: %v", err)
	}
	return recorder
}

func TestNoRangeServesTheWholeFile(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "a.mp4", data), "", maxStreamChunk)

	if got.Code != http.StatusOK {
		t.Fatalf("status = %d", got.Code)
	}
	if h := got.Header().Get("Accept-Ranges"); h != "bytes" {
		t.Fatalf("Accept-Ranges = %q", h)
	}
	if h := got.Header().Get("Content-Type"); h != "video/mp4" {
		t.Fatalf("Content-Type = %q", h)
	}
	if h := got.Header().Get("Content-Length"); h != "1000" {
		t.Fatalf("Content-Length = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data) {
		t.Fatal("body differs")
	}
}

func TestABoundedRangeServesExactlyThatSlice(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "b.mp4", data), "bytes=100-199", maxStreamChunk)

	if got.Code != http.StatusPartialContent {
		t.Fatalf("status = %d", got.Code)
	}
	if h := got.Header().Get("Content-Range"); h != "bytes 100-199/1000" {
		t.Fatalf("Content-Range = %q", h)
	}
	if h := got.Header().Get("Content-Length"); h != "100" {
		t.Fatalf("Content-Length = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[100:200]) {
		t.Fatal("body differs")
	}
}

func TestAnOpenEndedRangeRunsToTheEndAndMapsTheContainer(t *testing.T) {
	data := testBytes(500)
	got := stream(t, tempFile(t, "c.mkv", data), "bytes=200-", maxStreamChunk)

	if got.Code != http.StatusPartialContent {
		t.Fatalf("status = %d", got.Code)
	}
	if h := got.Header().Get("Content-Range"); h != "bytes 200-499/500" {
		t.Fatalf("Content-Range = %q", h)
	}
	if h := got.Header().Get("Content-Type"); h != "video/x-matroska" {
		t.Fatalf("Content-Type = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[200:]) {
		t.Fatal("body differs")
	}
}

func TestARangeBeyondTheFileIs416WithTheSize(t *testing.T) {
	got := stream(t, tempFile(t, "d.mp4", testBytes(100)), "bytes=500-", maxStreamChunk)

	if got.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d", got.Code)
	}
	if h := got.Header().Get("Content-Range"); h != "bytes */100" {
		t.Fatalf("Content-Range = %q", h)
	}
	if got.Body.Len() != 0 {
		t.Fatalf("body = %d bytes", got.Body.Len())
	}
}

func TestAMalformedRangeIsIgnoredAndServesTheWholeFile(t *testing.T) {
	data := testBytes(1000)
	for _, header := range []string{"bytes=abc", "bytes=", "bytes=5", "items=0-5", "bytes=9-3", "bytes=-x"} {
		t.Run(header, func(t *testing.T) {
			got := stream(t, tempFile(t, "e.mp4", data), header, maxStreamChunk)
			if got.Code != http.StatusOK {
				t.Fatalf("status = %d", got.Code)
			}
			if h := got.Header().Get("Accept-Ranges"); h != "bytes" {
				t.Fatalf("Accept-Ranges = %q", h)
			}
			if !bytes.Equal(got.Body.Bytes(), data) {
				t.Fatal("body differs")
			}
		})
	}
}

func TestASuffixRangeServesTheEnd(t *testing.T) {
	data := testBytes(100)
	got := stream(t, tempFile(t, "f.mp4", data), "bytes=-10", maxStreamChunk)
	if h := got.Header().Get("Content-Range"); h != "bytes 90-99/100" {
		t.Fatalf("Content-Range = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[90:]) {
		t.Fatal("body differs")
	}
}

func TestASuffixLongerThanTheFileServesAllOfIt(t *testing.T) {
	data := testBytes(100)
	got := stream(t, tempFile(t, "g.mp4", data), "bytes=-500", maxStreamChunk)
	if h := got.Header().Get("Content-Range"); h != "bytes 0-99/100" {
		t.Fatalf("Content-Range = %q", h)
	}
}

func TestOnlyTheFirstOfSeveralRangesIsServed(t *testing.T) {
	data := testBytes(100)
	got := stream(t, tempFile(t, "h.mp4", data), "bytes=0-9, 20-29", maxStreamChunk)
	if h := got.Header().Get("Content-Range"); h != "bytes 0-9/100" {
		t.Fatalf("Content-Range = %q", h)
	}
}

// The seek path: an open-ended range is capped to one window so a whole VOD can't stall a connection.
func TestAnOpenEndedRangeIsCappedToOneWindow(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "vod.mp4", data), "bytes=100-", 64)

	if got.Code != http.StatusPartialContent {
		t.Fatalf("status = %d", got.Code)
	}
	if h := got.Header().Get("Content-Range"); h != "bytes 100-163/1000" {
		t.Fatalf("Content-Range = %q", h)
	}
	if h := got.Header().Get("Content-Length"); h != "64" {
		t.Fatalf("Content-Length = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[100:164]) {
		t.Fatal("body differs")
	}
}

func TestTheNextWindowContinuesWhereTheLastLeftOff(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "vod.mp4", data), "bytes=164-", 64)
	if h := got.Header().Get("Content-Range"); h != "bytes 164-227/1000" {
		t.Fatalf("Content-Range = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[164:228]) {
		t.Fatal("body differs")
	}
}

func TestABoundedRangeInsideTheWindowIsNotPadded(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "vod.mp4", data), "bytes=100-149", 64)
	if h := got.Header().Get("Content-Range"); h != "bytes 100-149/1000" {
		t.Fatalf("Content-Range = %q", h)
	}
	if h := got.Header().Get("Content-Length"); h != "50" {
		t.Fatalf("Content-Length = %q", h)
	}
}

func TestAWindowPastTheEndStopsAtTheEnd(t *testing.T) {
	data := testBytes(1000)
	got := stream(t, tempFile(t, "vod.mp4", data), "bytes=980-", 64)
	if h := got.Header().Get("Content-Range"); h != "bytes 980-999/1000" {
		t.Fatalf("Content-Range = %q", h)
	}
	if !bytes.Equal(got.Body.Bytes(), data[980:]) {
		t.Fatal("body differs")
	}
}

func TestAnEmptyFileServesNothingAndAnyRangeIs416(t *testing.T) {
	path := tempFile(t, "empty.mp4", nil)
	if got := stream(t, path, "", maxStreamChunk); got.Code != http.StatusOK || got.Body.Len() != 0 {
		t.Fatalf("status = %d, body = %d", got.Code, got.Body.Len())
	}
	if got := stream(t, path, "bytes=0-", maxStreamChunk); got.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("status = %d", got.Code)
	}
}

func TestAFileThatIsGoneIsNotFoundBeforeAnythingIsSent(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/stream", nil)
	recorder := httptest.NewRecorder()

	err := streamFile(recorder, request, filepath.Join(t.TempDir(), "gone.mp4"), maxStreamChunk, quietLog())

	var failure *apiError
	if !errors.As(err, &failure) || failure.status != http.StatusNotFound {
		t.Fatalf("err = %v, want a 404", err)
	}
}

func TestContentTypes(t *testing.T) {
	cases := map[string]string{
		`C:\a.mp4`:    "video/mp4",
		`C:\a.MP4`:    "video/mp4",
		`C:\a.mkv`:    "video/x-matroska",
		`C:\a.mov`:    "video/quicktime",
		`C:\a.jpg`:    "image/jpeg",
		`C:\a.jpeg`:   "image/jpeg",
		`C:\a.bin`:    "application/octet-stream",
		`C:\no-ext`:   "application/octet-stream",
		`C:\a.mp4.gz`: "application/octet-stream",
	}
	for path, want := range cases {
		if got := contentType(path); got != want {
			t.Errorf("contentType(%q) = %q, want %q", path, got, want)
		}
	}
}

// failingWriter accepts okBytes and then fails.
type failingWriter struct {
	okBytes, written int
	failure          error
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.written+len(p) > f.okBytes {
		return 0, f.failure
	}
	f.written += len(p)
	return len(p), nil
}

func TestAClientLeavingMidStreamEndsTheCopy(t *testing.T) {
	data := bytes.NewReader(testBytes(200_000))
	writer := &failingWriter{okBytes: 65_536, failure: errors.New("wsasend: An established connection was aborted")}

	copyBody(writer, data, 200_000, "vod.mp4", quietLog())

	if writer.written != 65_536 {
		t.Fatalf("wrote %d bytes after the failure", writer.written)
	}
	if consumed := 200_000 - data.Len(); consumed > 2*65_536 {
		t.Fatalf("kept reading after the client left: %d bytes consumed", consumed)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

func TestAFileReadFailureStopsTheCopyShortOfTheContentLength(t *testing.T) {
	var sink bytes.Buffer
	copyBody(&sink, errReader{errors.New("drive removed")}, 100, "vod.mp4", quietLog())
	if sink.Len() != 0 {
		t.Fatalf("wrote %d bytes", sink.Len())
	}
}

func TestContentLengthMatchesTheBytesServed(t *testing.T) {
	for _, tc := range []struct {
		header string
		want   int
	}{{"", 1000}, {"bytes=0-0", 1}, {"bytes=999-", 1}, {"bytes=-1", 1}} {
		got := stream(t, tempFile(t, "vod.mp4", testBytes(1000)), tc.header, maxStreamChunk)
		if h := got.Header().Get("Content-Length"); h != strconv.Itoa(tc.want) || got.Body.Len() != tc.want {
			t.Errorf("%q: Content-Length = %q, body = %d, want %d", tc.header, h, got.Body.Len(), tc.want)
		}
	}
}
