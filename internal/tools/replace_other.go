//go:build !linux && !darwin

package tools

func renameNoReplace(workspace *Workspace, _ string, from, to string) error {
	// 硬链接创建是原子的，目标已存在时失败；随后删除临时名即可得到不覆盖的新文件。
	if err := workspace.rootFS.Link(from, to); err != nil {
		return err
	}
	return workspace.rootFS.Remove(from)
}

func renameExchange(*Workspace, string, string, string) error {
	return errAtomicReplaceUnsupported
}
