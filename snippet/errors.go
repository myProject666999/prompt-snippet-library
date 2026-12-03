package snippet

import (
	"errors"
	"strconv"
	"strings"
)

// 可通过 errors.Is 单独辨认的哨兵错误。
// 规格要求语法、缺失、循环、版本过高、损坏五类；名称错误在规格中被单独点名，
// 因此作为第六个哨兵提供。
var (
	ErrName    = errors.New("snippet: invalid snippet name")
	ErrSyntax  = errors.New("snippet: invalid reference syntax")
	ErrMissing = errors.New("snippet: missing snippet or version")
	ErrCycle   = errors.New("snippet: cyclic reference")
	ErrVersion = errors.New("snippet: unsupported format version")
	ErrCorrupt = errors.New("snippet: corrupt export data")
)

// Node 是循环路径上的一个“名称@版本”节点。
type Node struct {
	Name    string
	Version int
}

func (n Node) String() string {
	return n.Name + "@" + strconv.Itoa(n.Version)
}

// NameError: Publish 的片段名不合法。不占用版本号。
type NameError struct {
	err  error
	Name string
}

func newNameError(name string) *NameError {
	return &NameError{err: ErrName, Name: name}
}

func (e *NameError) Error() string {
	return "invalid snippet name: " + strconv.Quote(e.Name)
}

func (e *NameError) Unwrap() error { return e.err }

// SyntaxError: 正文里的引用语法不完整或不合法。
type SyntaxError struct {
	err error
	msg string
}

func newSyntaxError(msg string) *SyntaxError {
	return &SyntaxError{err: ErrSyntax, msg: msg}
}

func (e *SyntaxError) Error() string {
	return "invalid reference syntax: " + e.msg
}

func (e *SyntaxError) Unwrap() error { return e.err }

// MissingError: 引用的片段或版本不存在。
// Version 为 0 表示不带版本号的引用解析不到该名称（最新版本不存在）。
type MissingError struct {
	err     error
	Name    string
	Version int
}

func newMissingError(name string, ver int) *MissingError {
	return &MissingError{err: ErrMissing, Name: name, Version: ver}
}

func (e *MissingError) Error() string {
	if e.Version <= 0 {
		return "missing snippet: " + strconv.Quote(e.Name)
	}
	return "missing snippet version: " + e.Name + "@" + strconv.Itoa(e.Version)
}

func (e *MissingError) Unwrap() error { return e.err }

// Snippet 返回缺失的片段名。
func (e *MissingError) Snippet() string { return e.Name }

// MissingVersion 返回缺失的版本号；0 表示最新版本不存在。
func (e *MissingError) MissingVersion() int { return e.Version }

// CycleError: 沿引用展开时同一个名称加版本在路径上重复。
type CycleError struct {
	err  error
	Path []Node
}

func newCycleError(path []Node) *CycleError {
	return &CycleError{err: ErrCycle, Path: path}
}

func (e *CycleError) Error() string {
	parts := make([]string, len(e.Path))
	for i, n := range e.Path {
		parts[i] = n.String()
	}
	return "cyclic reference: " + strings.Join(parts, " -> ")
}

func (e *CycleError) Unwrap() error { return e.err }

// Nodes 取出完整循环路径，从触发检查的版本节点开始，到它第二次出现为止。
func (e *CycleError) Nodes() []Node {
	out := make([]Node, len(e.Path))
	copy(out, e.Path)
	return out
}

// VersionError: 导入数据的格式版本高于本库支持的版本。
type VersionError struct {
	err          error
	GotVersion   int
	MaxSupported int
}

func newVersionError(got, max int) *VersionError {
	return &VersionError{err: ErrVersion, GotVersion: got, MaxSupported: max}
}

func (e *VersionError) Error() string {
	return "unsupported format version: got " + strconv.Itoa(e.GotVersion) +
		", max supported " + strconv.Itoa(e.MaxSupported)
}

func (e *VersionError) Unwrap() error { return e.err }

// CorruptError: 魔数不对、内容截断或字节流无法解析。
type CorruptError struct {
	err error
	msg string
}

func newCorruptError(msg string) *CorruptError {
	return &CorruptError{err: ErrCorrupt, msg: msg}
}

func (e *CorruptError) Error() string {
	return "corrupt data: " + e.msg
}

func (e *CorruptError) Unwrap() error { return e.err }

// ImpactError 是 Impact 中某个片段在任一假设下展开失败时的隔离错误项。
type ImpactError struct {
	err   error
	Name  string
	Cycle *CycleError
}

func newImpactError(name string, cyc *CycleError) *ImpactError {
	return &ImpactError{err: cyc, Name: name, Cycle: cyc}
}

func (e *ImpactError) Error() string {
	return "impact check failed for " + e.Name + ": " + e.Cycle.Error()
}

func (e *ImpactError) Unwrap() error { return e.err }

// Snippet 返回展开失败的片段名。
func (e *ImpactError) Snippet() string { return e.Name }

// CycleError 返回导致失败的循环错误（含完整路径）。
func (e *ImpactError) CycleError() *CycleError { return e.Cycle }
