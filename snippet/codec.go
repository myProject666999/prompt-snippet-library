package snippet

import (
	"encoding/binary"
	"io"
	"sort"
)

// 二进制格式（格式版本 1）：
//
//	magic   [4]byte = "PSLB"
//	version 1 个字节（当前为 1）
//	snippet 数量（uvarint）
//	重复，按名称字典序：
//	    名称长度（uvarint）+ 名称 UTF-8 字节
//	    版本数（uvarint）
//	    重复，按发布先后：
//	        正文长度（uvarint）+ 正文 UTF-8 字节
//
// 所有长度均用 uvarint 编码；读取时任何越界都判定为损坏。
const formatVersion byte = 1

var magic = [4]byte{'P', 'S', 'L', 'B'}

// encodeBytes 把一个非负整数编码成 uvarint 字节串（结构指纹键也复用它）。
func encodeBytes(n int) string {
	var buf [binary.MaxVarintLen64]byte
	k := binary.PutUvarint(buf[:], uint64(n))
	return string(buf[:k])
}

// reader 在 io.Reader 之上提供严格的定长读取：缓冲耗尽即 ErrCorrupt，
// 不会把截断当成正常的 EOF 静默处理。
type reader struct {
	r   io.Reader
	buf [10]byte
}

func (rd *reader) byte_(what string) (byte, error) {
	_, err := io.ReadFull(rd.r, rd.buf[:1])
	if err != nil {
		return 0, newCorruptError("truncated while reading " + what)
	}
	return rd.buf[0], nil
}

func (rd *reader) uvarint(what string) (int, error) {
	// 逐字节读取，确保截断与“值溢出/超长编码”都被识别。
	var x uint64
	for i := 0; i < binary.MaxVarintLen64; i++ {
		b, err := rd.byte_(what)
		if err != nil {
			return 0, err
		}
		if i == binary.MaxVarintLen64-1 && b > 1 {
			return 0, newCorruptError("varint overflows 64 bits in " + what)
		}
		x |= uint64(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return int(x), nil
		}
	}
	return 0, newCorruptError("varint too long in " + what)
}

func (rd *reader) bytesN(n int, what string) ([]byte, error) {
	if n < 0 {
		return nil, newCorruptError("negative length in " + what)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(rd.r, buf); err != nil {
		return nil, newCorruptError("truncated while reading " + what)
	}
	return buf, nil
}

// Export 把库导出为字节序列。片段按名称字典序排列，每个片段的全部历史
// 版本按发布先后排列。
func (l *Library) Export() []byte {
	l.mu.RLock()
	st := l.st
	l.mu.RUnlock()

	names := make([]string, 0, len(st.snippets))
	for n := range st.snippets {
		names = append(names, n)
	}
	sort.Strings(names)

	var out []byte
	out = append(out, magic[:]...)
	out = append(out, formatVersion)
	out = append(out, encodeBytes(len(names))...)
	for _, n := range names {
		nb := []byte(n)
		out = append(out, encodeBytes(len(nb))...)
		out = append(out, nb...)
		vers := st.snippets[n].versions
		out = append(out, encodeBytes(len(vers))...)
		for _, v := range vers {
			bb := []byte(v.body)
			out = append(out, encodeBytes(len(bb))...)
			out = append(out, bb...)
		}
	}
	return out
}

// Import 用字节里的内容整体替换目标库。
//
// 字节先被完整读入并逐版本重建，然后对每个版本重新做缺失与循环检查：
// 不带版本号的引用解析到“导入后”的最新版本，因此排在前面的片段可以引用
// 排在后面的片段。任何失败（魔数/损坏/版本过高/语法/缺失/循环）都让目标库
// 保持导入之前的内容，不会被部分覆盖；只有全部成功才原子替换。
func (l *Library) Import(data []byte) error {
	l.mu.Lock()
	prev := l.st
	l.mu.Unlock()

	st, err := decodeAndValidate(data)
	if err != nil {
		// 失败：原样保留，直接返回错误。
		l.mu.Lock()
		l.st = prev
		l.mu.Unlock()
		return err
	}

	l.mu.Lock()
	l.st = st
	l.mu.Unlock()
	return nil
}

func decodeAndValidate(data []byte) (*state, error) {
	rd := &reader{r: newByteReader(data)}

	gotMagic, err := rd.bytesN(len(magic), "magic")
	if err != nil {
		return nil, err
	}
	for i := range magic {
		if gotMagic[i] != magic[i] {
			return nil, newCorruptError("bad magic")
		}
	}
	ver, err := rd.byte_("format version")
	if err != nil {
		return nil, err
	}
	if ver > formatVersion {
		return nil, newVersionError(int(ver), int(formatVersion))
	}
	if ver < formatVersion {
		// 目前只有版本 1；更低的版本没有定义，按损坏处理。
		return nil, newCorruptError("unknown lower format version")
	}

	nSnip, err := rd.uvarint("snippet count")
	if err != nil {
		return nil, err
	}
	st := newState()
	// 记录导出顺序，供逐版本重校验使用。
	type rootInfo struct {
		name string
		ver  int
	}
	var roots []rootInfo
	lastName := ""

	for i := 0; i < nSnip; i++ {
		nl, err := rd.uvarint("snippet name length")
		if err != nil {
			return nil, err
		}
		nb, err := rd.bytesN(nl, "snippet name")
		if err != nil {
			return nil, err
		}
		name := string(nb)
		if !validName(name) {
			return nil, newCorruptError("invalid stored snippet name " + name)
		}
		if i > 0 && name <= lastName {
			// 相等即重复名称；小于即未按字典序排列。
			return nil, newCorruptError("snippet names not strictly ordered: " + name)
		}
		lastName = name

		nVer, err := rd.uvarint("version count")
		if err != nil {
			return nil, err
		}
		if nVer == 0 {
			return nil, newCorruptError("snippet with no versions: " + name)
		}
		e := &entry{name: name}
		for k := 0; k < nVer; k++ {
			bl, err := rd.uvarint("body length")
			if err != nil {
				return nil, err
			}
			bb, err := rd.bytesN(bl, "snippet body")
			if err != nil {
				return nil, err
			}
			body := string(bb)
			segs, perr := parseBody(body)
			if perr != nil {
				return nil, newCorruptError("stored body failed syntax check: " + perr.Error())
			}
			e.versions = append(e.versions, &version{body: body, segs: segs})
			roots = append(roots, rootInfo{name: name, ver: k + 1})
		}
		st.snippets[name] = e
	}

	// 拒绝尾随垃圾：合法导出应当恰好被消费完。
	if rd.r.(*byteReader).remaining() != 0 {
		return nil, newCorruptError("unexpected trailing bytes")
	}

	// 完整读入后，按导出顺序逐版本重做缺失与循环检查。
	// 此时不带版本号的引用解析到的就是导入后的最新版本。
	for _, rt := range roots {
		if err := checkRoot(st, rt.name, rt.ver); err != nil {
			return nil, err
		}
	}
	return st, nil
}
