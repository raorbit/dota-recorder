package fsm

import (
	"bytes"
	"errors"
	"io"
	"os"
)

// A name and a size prove nothing about an archived copy. Every 0.1.x archiver up to 0.1.20 wrote its
// copy straight under the final "<id>-<name>" with CopyFileEx, which sizes the destination to full
// length before writing to it, so a copy cut short (a quit, an unattended update, Windows shutting
// down) is full size with a zeroed tail, and one whose drive lost its cache in a power cut can have a
// zeroed stretch anywhere. A recording an OS crash cut short can end in zeros too. So before boot
// recovery deletes a file because an archived copy holds its bytes, or keeps a row because of one, the
// two are compared end to end. 0.1.x's CrashRecoveryRunner judges copies the same way.

const (
	// copySampleBytes is how much the quick look reads at a file's start, middle and end.
	copySampleBytes = 64 * 1024
	// copyChunkBytes is how much of each file a comparison end to end reads at a time.
	copyChunkBytes = 1024 * 1024
)

// copyVerdict is what an archived copy is to the original it was made from.
type copyVerdict int

const (
	// copyWhole: read end to end, it holds the original's bytes.
	copyWhole copyVerdict = iota
	// copyLacking: read end to end, it holds the original's bytes, and zeros where the original has
	// data: cut short, or left with a stretch its drive never got. The original holds all of it.
	copyLacking
	// copyUnreadable: one of them couldn't be read, its drive is gone, say.
	copyUnreadable
	// copyDifferent: they differ in size, or where the copy holds data, so either may be the damaged one.
	copyDifferent
)

func (v copyVerdict) String() string {
	switch v {
	case copyWhole:
		return "the copy is whole"
	case copyLacking:
		return "the copy lacks data the original holds"
	case copyUnreadable:
		return "one of them could not be read"
	default:
		return "they differ where the copy holds data, so either of them may be the damaged one"
	}
}

// judgeCopy judges copyPath against the originalPath it was made from. Only a copy reading as zeros
// where the original holds data shows which of the two is damaged. An original damaged since it was
// copied (a bad sector, a file system error) can read as anything, zeros included, or not at all, so
// a pair that differs where the copy holds data is copyDifferent and one that can't be read
// copyUnreadable: neither is taken for the damaged one.
//
// The first, middle and last 64 KiB settle only those two. copyWhole and copyLacking each end with a
// file deleted or a row kept on a file, so they take a read end to end: a stretch a copy's drive never
// got can sit anywhere, and the samples see it only where it overlaps them.
func judgeCopy(copyPath, originalPath string) copyVerdict {
	switch compareCopy(copyPath, originalPath, false) {
	case likeDifferent:
		return copyDifferent
	case likeUnreadable:
		return copyUnreadable
	}
	switch compareCopy(copyPath, originalPath, true) {
	case likeSame:
		return copyWhole
	case likeCopyLacksData:
		return copyLacking
	case likeUnreadable:
		return copyUnreadable
	}
	return copyDifferent
}

// copyLikeness is how a copy's bytes compare with its original's, where compareCopy read them.
type copyLikeness int

const (
	likeSame copyLikeness = iota
	// likeCopyLacksData: alike, but where the copy reads as zeros.
	likeCopyLacksData
	// likeDifferent: of different sizes, or apart somewhere the copy holds data.
	likeDifferent
	likeUnreadable
)

// compareCopy compares copyPath with originalPath at their first, middle and last 64 KiB, or with
// endToEnd all of them, a megabyte at a time through one pair of buffers: a read end to end can run
// to gigabytes.
func compareCopy(copyPath, originalPath string, endToEnd bool) copyLikeness {
	copyFile, err := os.Open(copyPath)
	if err != nil {
		return likeUnreadable
	}
	defer copyFile.Close()
	originalFile, err := os.Open(originalPath)
	if err != nil {
		return likeUnreadable
	}
	defer originalFile.Close()
	copyInfo, err := copyFile.Stat()
	if err != nil {
		return likeUnreadable
	}
	originalInfo, err := originalFile.Stat()
	if err != nil {
		return likeUnreadable
	}
	size := copyInfo.Size()
	if originalInfo.Size() != size {
		return likeDifferent
	}

	stretch := int64(copySampleBytes)
	if endToEnd {
		stretch = copyChunkBytes
	}
	stretch = min(stretch, size)
	copyBuffer := make([]byte, stretch)
	originalBuffer := make([]byte, stretch)
	likeness := likeSame
	compareAt := func(at int64) bool {
		copyRead, copyErr := readAt(copyFile, copyBuffer, at)
		originalRead, originalErr := readAt(originalFile, originalBuffer, at)
		switch {
		case copyErr != nil || originalErr != nil:
			likeness = likeUnreadable
		case copyRead != originalRead:
			likeness = likeDifferent // one of them changed size while it was read
		default:
			likeness = compareStretch(likeness, copyBuffer[:copyRead], originalBuffer[:originalRead])
		}
		return likeness != likeDifferent && likeness != likeUnreadable
	}
	if endToEnd {
		for at := int64(0); at < size; at += copyChunkBytes {
			if !compareAt(at) {
				break
			}
		}
		return likeness
	}
	for _, at := range []int64{0, max(0, size/2-copySampleBytes/2), max(0, size-copySampleBytes)} {
		if !compareAt(at) {
			break
		}
	}
	return likeness
}

// readAt fills buffer from file at offset at, short only at the file's end.
func readAt(file *os.File, buffer []byte, at int64) (int, error) {
	n, err := file.ReadAt(buffer, at)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return n, err
}

// compareStretch is soFar, made less alike by what one stretch of a copy's and its original's bytes
// shows. Where the copy reads as zeros it can only lack data, never differ.
func compareStretch(soFar copyLikeness, copyBytes, originalBytes []byte) copyLikeness {
	const block = 4096
	for len(copyBytes) > 0 {
		n := min(block, len(copyBytes))
		if !bytes.Equal(copyBytes[:n], originalBytes[:n]) {
			for i := range n {
				if copyBytes[i] != originalBytes[i] {
					if copyBytes[i] != 0 {
						return likeDifferent
					}
					soFar = likeCopyLacksData
				}
			}
		}
		copyBytes, originalBytes = copyBytes[n:], originalBytes[n:]
	}
	return soFar
}
