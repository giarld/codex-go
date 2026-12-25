package proxy

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// Keep small bodies and the last partial block in memory. Only authenticated
// ciphertext goes to disk. Both the key and expected block count stay local
// to this request. A spool has a single write phase followed by reads.
const spoolBlock = 1 << 20

var errSpool = errors.New("codex-go: 无法暂存请求，请检查临时目录权限及磁盘空间")

type requestSpool struct {
	tail bytes.Buffer
	file *os.File
	aead cipher.AEAD
	size int64
	err  error
}

func (s *requestSpool) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		if s.tail.Len() == spoolBlock {
			if err := s.spill(); err != nil {
				s.err = errSpool
				return written, s.err
			}
			s.tail.Reset()
		}
		n := min(len(p), spoolBlock-s.tail.Len())
		s.tail.Write(p[:n])
		written += n
		s.size += int64(n)
		p = p[n:]
	}
	return written, nil
}

func (s *requestSpool) spill() error {
	if s.file == nil {
		var key [32]byte
		rand.Read(key[:])
		block, err := aes.NewCipher(key[:])
		if err != nil {
			return err
		}
		s.aead, err = cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			return err
		}
		s.file, err = os.CreateTemp("", "codex-go-body-*")
		if err != nil {
			return err
		}
	}
	// Bind each full block to its position to reject reordering.
	aad := binary.BigEndian.AppendUint64(nil, uint64(s.size/spoolBlock-1))
	_, err := s.file.Write(s.aead.Seal(nil, nil, s.tail.Bytes(), aad))
	return err
}

func (s *requestSpool) reader() io.Reader {
	tail := bytes.NewReader(s.tail.Bytes())
	if s.file == nil {
		return tail
	}
	return io.MultiReader(&blockReader{
		file: s.file, aead: s.aead, blocks: (s.size - 1) / spoolBlock,
		buf: make([]byte, spoolBlock+s.aead.Overhead()),
	}, tail)
}

func (s *requestSpool) close() {
	if s.file != nil {
		s.file.Close()
		os.Remove(s.file.Name())
		s.file = nil
	}
}

type blockReader struct {
	file          *os.File
	aead          cipher.AEAD
	index, blocks int64
	buf, plain    []byte
}

func (r *blockReader) Read(p []byte) (int, error) {
	if len(r.plain) == 0 {
		if r.index == r.blocks {
			return 0, io.EOF
		}
		if _, err := r.file.ReadAt(r.buf, r.index*int64(len(r.buf))); err != nil {
			return 0, errSpool
		}
		aad := binary.BigEndian.AppendUint64(nil, uint64(r.index))
		plain, err := r.aead.Open(r.buf[:0], nil, r.buf, aad)
		if err != nil {
			return 0, errSpool
		}
		r.plain = plain
		r.index++
	}
	n := copy(p, r.plain)
	r.plain = r.plain[n:]
	return n, nil
}
