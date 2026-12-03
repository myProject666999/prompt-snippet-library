package snippet

import "io"

// byteReader 把一段字节适配成 io.Reader，供 reader 用 io.ReadFull 做严格读取。
type byteReader struct {
	data []byte
	pos  int
}

func newByteReader(data []byte) *byteReader { return &byteReader{data: data} }

func (b *byteReader) Read(p []byte) (int, error) {
	if b.pos >= len(b.data) {
		return 0, io.EOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += n
	return n, nil
}

func (b *byteReader) remaining() int { return len(b.data) - b.pos }
