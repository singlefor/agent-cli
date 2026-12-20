package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var (
	ErrOutsideWorkspace = errors.New("path is outside workspace")
	ErrInvalidPath      = errors.New("invalid workspace path")
	ErrNotRegularFile   = errors.New("target is not a regular file")
	ErrNotDirectory     = errors.New("target is not a directory")
	ErrTargetChanged    = errors.New("target changed after approval")
)

type Workspace struct {
	root   string
	rootFS *os.Root
}

type ResolvedPath struct {
	Canonical string
	Relative  string
	Exists    bool
}

func OpenWorkspace(dir string) (*Workspace, error) {
	if dir == "" {
		dir = "."
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace path: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace symlinks: %w", err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return nil, fmt.Errorf("stat workspace: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("workspace is not a directory")
	}
	rootFS, err := os.OpenRoot(canonical)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	return &Workspace{root: canonical, rootFS: rootFS}, nil
}

func (w *Workspace) Close() error {
	if w == nil || w.rootFS == nil {
		return nil
	}
	return w.rootFS.Close()
}

func (w *Workspace) Root() string {
	return w.root
}

func (w *Workspace) ResolveExisting(input string) (ResolvedPath, error) {
	candidate, err := w.candidate(input)
	if err != nil {
		return ResolvedPath{}, err
	}
	canonical, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return ResolvedPath{}, fmt.Errorf("%w: path does not resolve", ErrInvalidPath)
	}
	relative, err := w.relative(canonical)
	if err != nil {
		return ResolvedPath{}, err
	}
	return ResolvedPath{
		Canonical: canonical,
		Relative:  filepath.ToSlash(relative),
		Exists:    true,
	}, nil
}

func (w *Workspace) ResolveTarget(input string) (ResolvedPath, error) {
	candidate, err := w.candidate(input)
	if err != nil {
		return ResolvedPath{}, err
	}
	_, statErr := os.Lstat(candidate)
	if statErr == nil {
		canonical, resolveErr := filepath.EvalSymlinks(candidate)
		if resolveErr != nil {
			return ResolvedPath{}, fmt.Errorf("%w: target does not resolve", ErrInvalidPath)
		}
		relative, relativeErr := w.relative(canonical)
		if relativeErr != nil {
			return ResolvedPath{}, relativeErr
		}
		return ResolvedPath{
			Canonical: canonical,
			Relative:  filepath.ToSlash(relative),
			Exists:    true,
		}, nil
	}
	if !errors.Is(statErr, os.ErrNotExist) {
		return ResolvedPath{}, fmt.Errorf("%w: cannot inspect target", ErrInvalidPath)
	}

	// 叶节点尚不存在时仍要先解析现有父目录，防止通过父级符号链接逃出工作区。
	parent := filepath.Dir(candidate)
	parentInfo, parentErr := os.Stat(parent)
	if parentErr != nil || !parentInfo.IsDir() {
		return ResolvedPath{}, fmt.Errorf("%w: parent directory does not exist", ErrInvalidPath)
	}
	parentCanonical, parentErr := filepath.EvalSymlinks(parent)
	if parentErr != nil {
		return ResolvedPath{}, fmt.Errorf("%w: parent does not resolve", ErrInvalidPath)
	}
	if _, parentErr = w.relative(parentCanonical); parentErr != nil {
		return ResolvedPath{}, parentErr
	}
	canonical := filepath.Join(parentCanonical, filepath.Base(candidate))
	relative, relativeErr := w.relative(canonical)
	if relativeErr != nil {
		return ResolvedPath{}, relativeErr
	}
	return ResolvedPath{
		Canonical: canonical,
		Relative:  filepath.ToSlash(relative),
		Exists:    false,
	}, nil
}

func (w *Workspace) candidate(input string) (string, error) {
	if input == "" || strings.ContainsRune(input, '\x00') {
		return "", ErrInvalidPath
	}
	if filepath.IsAbs(input) {
		return filepath.Clean(input), nil
	}
	return filepath.Join(w.root, filepath.FromSlash(input)), nil
}

func (w *Workspace) relative(canonical string) (string, error) {
	relative, err := filepath.Rel(w.root, canonical)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		// 必须按路径段判断包含关系，不能使用字符串前缀，否则会误放行同前缀的兄弟目录。
		return "", ErrOutsideWorkspace
	}
	return relative, nil
}

func relativeNative(relative string) string {
	return filepath.FromSlash(relative)
}
