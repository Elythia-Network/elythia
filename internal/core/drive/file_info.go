package drive

import (
	"crypto/md5"
	"encoding/hex"
	"io"
)

// FileInfo holds the result of analysing an uploaded file's bytes.
type FileInfo struct {
	Body     []byte
	Size     int
	MD5      string
	MimeType string
}

// AnalyseFile reads the entire body and computes its size, md5 hash, and mime
// type. Phase 2.5 はメモリにバッファするシンプル実装。大きいファイルは将来
// streaming に置き換える。
func AnalyseFile(body io.Reader) (*FileInfo, error) {
	b, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}
	return AnalyseBytes(b), nil
}

// AnalyseBytes is AnalyseFile for a body that is already in memory. The result
// shares body instead of copying it, so the caller must not modify it.
func AnalyseBytes(body []byte) *FileInfo {
	sum := md5.Sum(body)
	return &FileInfo{
		Body:     body,
		Size:     len(body),
		MD5:      hex.EncodeToString(sum[:]),
		MimeType: DetectMIME(body),
	}
}
