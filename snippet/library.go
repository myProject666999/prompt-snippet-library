// Package snippet 实现一个纯内存的提示词片段库：带版本的片段发布、
// 引用展开（可固定版本或跟随最新版本）、展开锁、快照、影响面分析，
// 以及字节序列导出/导入。仅依赖 Go 标准库。
package snippet

import (
	"sort"
	"strconv"
	"strings"
	"sync"
)

// 段类型：正文被切分成“普通文字”和“引用”两种段。
const (
	segText = iota
	segRef
)

type segment struct {
	kind    int
	text    string // 普通文字（转义已处理）
	refName string // 引用的片段名
	pinned  bool   // 是否固定版本
	ver     int    // 固定时的版本号
}

type version struct {
	body string
	segs []segment
}

type entry struct {
	name     string
	versions []*version
}

// state 是库的不可变快照状态。每次成功发布/导入都生成一份新的 state，
// 靠原子替换 state 指针实现线性一致；旧 state 被 Snapshot 或进行中的
// 展开持有后永不修改。
type state struct {
	snippets map[string]*entry
}

func newState() *state {
	return &state{snippets: map[string]*entry{}}
}

// clone 深拷贝整份状态（段对象只读，可直接共享）。
func (s *state) clone() *state {
	cp := &state{snippets: make(map[string]*entry, len(s.snippets))}
	for name, e := range s.snippets {
		vs := make([]*version, len(e.versions))
		copy(vs, e.versions)
		cp.snippets[name] = &entry{name: name, versions: vs}
	}
	return cp
}

func (s *state) latest(name string) (*entry, int) {
	e, ok := s.snippets[name]
	if !ok || len(e.versions) == 0 {
		return nil, 0
	}
	return e, len(e.versions)
}

// resolveUnpinned: 不带版本号的引用在给定状态下解析到最新版本。
func (s *state) resolveUnpinned(name string) (*entry, int, bool) {
	e, v := s.latest(name)
	if e == nil {
		return nil, 0, false
	}
	return e, v, true
}

// Library 是并发安全的片段库。
type Library struct {
	mu sync.RWMutex
	st *state

	// preCommit 仅用于测试并发：在候选版本通过全部校验之后、写入之前调用，
	// 调用时不持有任何锁，调用方可以在此制造线程交错。
	preCommit func(name string, ver int)
}

// New 创建一个空库。
func New() *Library {
	return &Library{st: newState()}
}

// validName: 名称只允许小写字母、数字、连字符和下划线，且不能为空。
func validName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			continue
		}
		return false
	}
	return true
}

// parseBody 把正文切分成段，并完整地做语法检查。
//
// 规则：
//   - “<<名称>>”或“<<名称@正整数>>”是引用；
//   - 反斜杠紧跟“<<”时输出“<<”字面量并吞掉反斜杠，该段不算引用，
//     其后孤立的“>>”只是普通文字；
//   - 反斜杠不紧跟“<<”时是普通字符（原样保留）；
//   - 缺少结尾“>>”、引用名不合法、@ 后不是正整数均为语法错误。
func parseBody(body string) ([]segment, error) {
	var segs []segment
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			segs = append(segs, segment{kind: segText, text: lit.String()})
			lit.Reset()
		}
	}

	for i := 0; i < len(body); {
		// 转义：反斜杠紧跟两个小于号。
		if body[i] == '\\' && i+3 < len(body) && body[i+1] == '<' && body[i+2] == '<' {
			lit.WriteString("<<")
			i += 3
			continue
		}
		// 不是紧跟 << 的反斜杠：普通字符。
		if body[i] != '<' {
			lit.WriteByte(body[i])
			i++
			continue
		}
		// 单个 '<'（后面凑不齐 <<）是普通文字。
		if i+1 >= len(body) || body[i+1] != '<' {
			lit.WriteByte('<')
			i++
			continue
		}

		// 进入引用，查找结尾的 >>。
		j := i + 2
		end := strings.Index(body[j:], ">>")
		if end < 0 {
			return nil, newSyntaxError("reference missing closing '>>'")
		}
		inner := body[j : j+end]
		namePart := inner
		ver := 0
		pinned := false
		if at := strings.IndexByte(inner, '@'); at >= 0 {
			namePart = inner[:at]
			numPart := inner[at+1:]
			// 必须是非空的纯数字；前导 0 不算正整数写法（"0"/"01" 拒绝）。
			if numPart == "" {
				return nil, newSyntaxError("empty version after '@'")
			}
			for k := 0; k < len(numPart); k++ {
				if numPart[k] < '0' || numPart[k] > '9' {
					return nil, newSyntaxError("version after '@' is not a positive integer")
				}
			}
			if numPart[0] == '0' {
				return nil, newSyntaxError("version after '@' must be a positive integer without leading zeros")
			}
			for k := 0; k < len(numPart); k++ {
				ver = ver*10 + int(numPart[k]-'0')
			}
			if ver <= 0 {
				return nil, newSyntaxError("version after '@' must be a positive integer")
			}
			pinned = true
		}
		if !validName(namePart) {
			return nil, newSyntaxError("invalid referenced name " + strconv.Quote(namePart))
		}
		flush()
		segs = append(segs, segment{
			kind: segRef, refName: namePart, pinned: pinned, ver: ver,
		})
		i = j + end + 2
	}
	flush()
	return segs, nil
}

// checkRoot 在给定状态上，从根节点出发做两阶段校验：
// 先找缺失（缺失优先于循环），再按正文引用顺序深度优先找第一个重复节点。
// root 必须已经以“已存在”的身份放进 st。
//
// 两个阶段都用带 done 集合的显式栈：菱形图里同一节点会被多条路径引用，
// 已完整处理过的子树直接跳过，从而在 l0..l40 这类双引用深链上保持线性。
func checkRoot(st *state, rootName string, rootVer int) error {
	root := Node{Name: rootName, Version: rootVer}

	// 阶段一：缺失检查。
	{
		done := map[Node]bool{}
		stack := []Node{root}
		for len(stack) > 0 {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if done[n] {
				continue
			}
			done[n] = true
			e, ok := st.snippets[n.Name]
			if !ok || n.Version < 1 || n.Version > len(e.versions) {
				return newMissingError(n.Name, n.Version)
			}
			// 逆序压栈，使正文里靠前的引用先被弹出处理。
			segs := e.versions[n.Version-1].segs
			for i := len(segs) - 1; i >= 0; i-- {
				sg := segs[i]
				if sg.kind != segRef {
					continue
				}
				if sg.pinned {
					stack = append(stack, Node{Name: sg.refName, Version: sg.ver})
				} else {
					_, v, ok := st.resolveUnpinned(sg.refName)
					if !ok {
						return newMissingError(sg.refName, 0)
					}
					stack = append(stack, Node{Name: sg.refName, Version: v})
				}
			}
		}
	}

	// 阶段二：循环检查。节点身份是“名称加版本”；按引用出现顺序深度优先，
	// 报告路径上第一个重复，路径从根开始、到该节点第二次出现为止。
	type frame struct {
		node Node
		idx  int
	}
	path := []Node{root}
	onPath := map[Node]bool{root: true}
	done := map[Node]bool{}
	stack := []frame{{node: root}}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		e := st.snippets[top.node.Name]
		segs := e.versions[top.node.Version-1].segs

		if top.idx >= len(segs) {
			done[top.node] = true
			delete(onPath, top.node)
			stack = stack[:len(stack)-1]
			path = path[:len(path)-1]
			continue
		}
		sg := segs[top.idx]
		top.idx++
		if sg.kind != segRef {
			continue
		}
		var nv int
		if sg.pinned {
			nv = sg.ver
		} else {
			_, nv, _ = st.resolveUnpinned(sg.refName)
		}
		n := Node{Name: sg.refName, Version: nv}
		if onPath[n] {
			path = append(path, n)
			return newCycleError(append([]Node(nil), path...))
		}
		if done[n] {
			continue // 菱形：已完整展开过的子树无环，不再进入。
		}
		onPath[n] = true
		path = append(path, n)
		stack = append(stack, frame{node: n})
	}
	return nil
}

// Publish 为同名片段追加一个新版本，版本号从 1 开始，返回新版本号。
// 被拒绝（名称/语法/缺失/循环）时不留下任何版本，下一次发布仍拿到该版本号。
func (l *Library) Publish(name, body string) (int, error) {
	if !validName(name) {
		return 0, newNameError(name)
	}
	segs, err := parseBody(body)
	if err != nil {
		return 0, err
	}

	// 乐观并发：先在当前快照上完整校验（读锁），提交前再拿写锁重新校验，
	// 保证两个互相引用的并发发布不会同时成功。
	l.mu.RLock()
	base := l.st
	l.mu.RUnlock()

	ver, _, err := l.prepare(base, name, body, segs)
	if err != nil {
		return 0, err
	}
	if l.preCommit != nil {
		// 不持锁调用，供测试制造“都通过检查、停在写入之前”的交错。
		l.preCommit(name, ver)
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	// 期间若已有同名发布写入，版本号会变化，必须基于最新状态重算。
	ver2, virtual2, err := l.prepare(l.st, name, body, segs)
	if err != nil {
		return 0, err
	}
	l.st = virtual2
	return ver2, nil
}

// prepare 在给定状态上构造“候选版本已存在”的虚拟状态并完成全部校验。
// 返回候选版本号与校验通过的虚拟状态。
func (l *Library) prepare(base *state, name, body string, segs []segment) (int, *state, error) {
	st := base.clone()
	e, ok := st.snippets[name]
	if !ok {
		e = &entry{name: name}
		st.snippets[name] = e
	}
	candVer := len(e.versions) + 1
	e.versions = append(e.versions, &version{body: body, segs: segs})
	if err := checkRoot(st, name, candVer); err != nil {
		return 0, nil, err
	}
	return candVer, st, nil
}

// Lock 记录一次展开中所有“不带版本号”的引用实际解析到的版本，
// 只含这次展开里用到的名称。
type Lock struct {
	versions map[string]int
}

// Version 查询锁中某名称记录的版本；ok 为 false 表示该名称不在锁里。
func (lk Lock) Version(name string) (v int, ok bool) {
	if lk.versions == nil {
		return 0, false
	}
	v, ok = lk.versions[name]
	return
}

// Names 返回锁中全部名称（无序，供测试/检视）。
func (lk Lock) Names() []string {
	out := make([]string, 0, len(lk.versions))
	for n := range lk.versions {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Expand 展开指定名称的指定版本，ver 为 0 表示最新版本。
// old 为 nil 时生成一把新锁；非 nil 时按旧锁解析、并把新用到的名称补进新锁。
func (l *Library) Expand(name string, ver int, old *Lock) (string, Lock, error) {
	l.mu.RLock()
	st := l.st
	l.mu.RUnlock()
	return expandOn(st, name, ver, old)
}

func expandOn(st *state, name string, ver int, old *Lock) (string, Lock, error) {
	e, ok := st.snippets[name]
	if !ok {
		return "", Lock{}, newMissingError(name, 0)
	}
	rootVer := ver
	if rootVer == 0 {
		rootVer = len(e.versions)
	}
	if rootVer < 1 || rootVer > len(e.versions) {
		return "", Lock{}, newMissingError(name, rootVer)
	}

	var out strings.Builder
	newLock := Lock{versions: map[string]int{}}
	used := map[string]bool{}

	type frame struct {
		name string
		ver  int
		idx  int
	}
	root := Node{Name: name, Version: rootVer}
	path := []Node{root}
	onPath := map[Node]bool{root: true}
	// 注意：这里刻意不做“已展开节点”去重。菱形引用不是循环，同一节点被两条
	// 路径各引用一次就要各展开一次、正文各输出一次。显式栈的深度只取决于
	// 引用链深度，重复访问表现为更多次入栈/出栈而非更深的栈，l40 也安全。
	stack := []frame{{name: name, ver: rootVer, idx: 0}}

	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		e := st.snippets[top.name]
		segs := e.versions[top.ver-1].segs
		if top.idx >= len(segs) {
			n := Node{Name: top.name, Version: top.ver}
			delete(onPath, n)
			stack = stack[:len(stack)-1]
			path = path[:len(path)-1]
			continue
		}
		sg := segs[top.idx]
		top.idx++

		if sg.kind == segText {
			out.WriteString(sg.text)
			continue
		}

		// 引用：决定解析到的版本。
		var nv int
		if sg.pinned {
			nv = sg.ver // 显式 @版本：始终按写明的版本，不进锁。
		} else if old != nil {
			if v, ok := old.Version(sg.refName); ok {
				nv = v // 旧锁里有的名称按锁解析。
			} else {
				_, v, ok := st.resolveUnpinned(sg.refName)
				if !ok {
					return "", Lock{}, newMissingError(sg.refName, 0)
				}
				nv = v
			}
		} else {
			_, v, ok := st.resolveUnpinned(sg.refName)
			if !ok {
				return "", Lock{}, newMissingError(sg.refName, 0)
			}
			nv = v
		}
		if !sg.pinned {
			// 锁记录解析结果（含沿用旧锁与新解析的名称），但只保留本次用到的。
			newLock.versions[sg.refName] = nv
			used[sg.refName] = true
		}

		refE, ok := st.snippets[sg.refName]
		if !ok || nv < 1 || nv > len(refE.versions) {
			// 正常发布/导入保证不会走到这里；旧锁只可能引用历史上存在过的版本，
			// 而版本永不删除，因此这只是防御性分支。
			if sg.pinned {
				return "", Lock{}, newMissingError(sg.refName, nv)
			}
			return "", Lock{}, newMissingError(sg.refName, 0)
		}

		n := Node{Name: sg.refName, Version: nv}
		if onPath[n] {
			path = append(path, n)
			return "", Lock{}, newCycleError(append([]Node(nil), path...))
		}
		onPath[n] = true
		path = append(path, n)
		stack = append(stack, frame{name: sg.refName, ver: nv, idx: 0})
	}

	// 只保留本次展开实际用到的名称。
	for n := range newLock.versions {
		if !used[n] {
			delete(newLock.versions, n)
		}
	}
	return out.String(), newLock, nil
}

// View 是库的只读快照视图，其上的展开不受之后任何发布影响。
type View struct {
	st *state
}

// Snapshot 返回当前状态的只读视图。
func (l *Library) Snapshot() *View {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return &View{st: l.st}
}

// Expand 在快照视图上展开，语义与 Library.Expand 相同。
func (v *View) Expand(name string, ver int, old *Lock) (string, Lock, error) {
	return expandOn(v.st, name, ver, old)
}

// Has 报告快照中是否存在该名称。
func (v *View) Has(name string) bool {
	_, ok := v.st.snippets[name]
	return ok
}

// Versions 返回快照中某名称的版本数（不存在返回 0）。
func (v *View) Versions(name string) int {
	e, ok := v.st.snippets[name]
	if !ok {
		return 0
	}
	return len(e.versions)
}

// Names 返回快照中全部片段名，按字典序排列。
func (v *View) Names() []string {
	out := make([]string, 0, len(v.st.snippets))
	for n := range v.st.snippets {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Impact 回答：名称为 x 的片段从版本 p 变到版本 q，哪些别的片段的
// “最新版本展开结果”会变。
//
// 比较两个假设：x 的最新版本分别被钉成 p 与 q，其余片段最新版本照现状。
// p 或 q 不是 x 的已有版本时返回缺失错误（整个调用失败）。
// 某个片段在任一假设下展开失败（只会是循环）时不进名称列表，
// 而进入返回的错误项，Impact 本身不因此失败。
type ImpactResult struct {
	Changed []string       // 展开文字确实变化的片段名（不含 x），字典序
	Errors  []*ImpactError // 任一假设下展开失败的片段
}

func (l *Library) Impact(x string, p, q int) (*ImpactResult, error) {
	l.mu.RLock()
	st := l.st
	l.mu.RUnlock()

	xe, ok := st.snippets[x]
	if !ok {
		return nil, newMissingError(x, 0)
	}
	if p < 1 || p > len(xe.versions) {
		return nil, newMissingError(x, p)
	}
	if q < 1 || q > len(xe.versions) {
		return nil, newMissingError(x, q)
	}

	names := make([]string, 0, len(st.snippets))
	for n := range st.snippets {
		if n != x {
			names = append(names, n)
		}
	}
	sort.Strings(names)

	res := &ImpactResult{Changed: []string{}}
	intern := newInterner()
	prP := newPrinter(st, map[string]int{x: p}, intern)
	prQ := newPrinter(st, map[string]int{x: q}, intern)

	for _, n := range names {
		latest := len(st.snippets[n].versions)
		root := Node{Name: n, Version: latest}

		idP, errP := prP.fp(root)
		idQ, errQ := prQ.fp(root)
		if errP != nil {
			res.Errors = append(res.Errors, newImpactError(n, errP))
			continue
		}
		if errQ != nil {
			res.Errors = append(res.Errors, newImpactError(n, errQ))
			continue
		}
		if idP != idQ {
			res.Changed = append(res.Changed, n)
		}
	}
	return res, nil
}

// intern 把不可变的结构键串映射成紧凑整数 id；两个假设共用一个 intern，
// 从而结构相同的展开得到相同 id，结构不同则 id 必不同。
type interner struct {
	seen map[string]int
	next int
}

func newInterner() *interner {
	return &interner{seen: map[string]int{}}
}

func (in *interner) id(key string) int {
	if v, ok := in.seen[key]; ok {
		return v
	}
	in.next++
	in.seen[key] = in.next
	return in.next
}

// printer 在某个“最新版本覆盖假设”下，计算节点展开内容的结构指纹 id。
// 不实际拼接全文，避免菱形/大深度场景下的指数级字符串分配。
type printer struct {
	st       *state
	override map[string]int // 假设下被改写“最新版本”的名称
	intern   *interner
	memo     map[Node]int
	path     []Node
	onPath   map[Node]bool
}

func newPrinter(st *state, override map[string]int, in *interner) *printer {
	return &printer{
		st:       st,
		override: override,
		intern:   in,
		memo:     map[Node]int{},
		onPath:   map[Node]bool{},
	}
}

func (pr *printer) latestVer(name string) int {
	if v, ok := pr.override[name]; ok {
		return v
	}
	return len(pr.st.snippets[name].versions)
}

func (pr *printer) fp(n Node) (int, *CycleError) {
	if id, ok := pr.memo[n]; ok {
		return id, nil
	}
	if pr.onPath[n] {
		return 0, newCycleError(append([]Node(nil), append(pr.path, n)...))
	}
	pr.onPath[n] = true
	pr.path = append(pr.path, n)

	var key strings.Builder
	key.WriteByte('N') // 节点前缀，与文字段区分
	e := pr.st.snippets[n.Name]
	for _, sg := range e.versions[n.Version-1].segs {
		switch sg.kind {
		case segText:
			key.WriteByte('T')
			key.WriteString(encodeBytes(len(sg.text)))
			key.WriteString(sg.text)
		default:
			var nv int
			if sg.pinned {
				nv = sg.ver
			} else {
				nv = pr.latestVer(sg.refName)
			}
			child, err := pr.fp(Node{Name: sg.refName, Version: nv})
			if err != nil {
				return 0, err
			}
			key.WriteByte('R')
			if sg.pinned {
				key.WriteByte('1')
			} else {
				key.WriteByte('0')
			}
			key.WriteString(encodeBytes(len(sg.refName)))
			key.WriteString(sg.refName)
			key.WriteString(encodeBytes(child))
		}
	}

	pr.path = pr.path[:len(pr.path)-1]
	delete(pr.onPath, n)
	id := pr.intern.id(key.String())
	pr.memo[n] = id
	return id, nil
}
