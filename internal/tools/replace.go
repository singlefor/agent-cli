package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// replaceTargetConditional 先完成原子替换，再验证被换出的旧文件摘要。
// 若竞争写入抢先改变了目标，则原子换回，避免静默覆盖普通并发编辑。
func replaceTargetConditional(
	ctx context.Context,
	workspace *Workspace,
	directory string,
	tempName string,
	target string,
	existed bool,
	originalSHA256 *string,
	targetSHA256 string,
) (bool, error) {
	if !existed {
		err := renameNoReplace(workspace, directory, tempName, target)
		if err != nil {
			if isTargetExistsError(err) {
				return false, ErrTargetChanged
			}
			return false, err
		}
		return true, nil
	}
	if err := renameExchange(workspace, directory, tempName, target); err != nil {
		if isTargetExistsError(err) || errors.Is(err, os.ErrNotExist) {
			return false, ErrTargetChanged
		}
		return false, err
	}
	// 交换成功后目标已经是新内容；从这里开始任何失败都必须按已应用上报。
	if originalSHA256 == nil {
		return true, errors.New("missing original target digest for conditional replace")
	}
	info, err := workspace.rootFS.Lstat(tempName)
	if err != nil {
		return true, fmt.Errorf("inspect displaced target: %w", err)
	}
	if !info.Mode().IsRegular() {
		return true, errors.New("displaced target is not a regular file")
	}
	_, digest, _, err := hashRegularFileFn(context.WithoutCancel(ctx), workspace.rootFS, tempName, 0)
	if err != nil {
		return true, fmt.Errorf("verify displaced target: %w", err)
	}
	if digest != *originalSHA256 {
		return reconcileConflict(ctx, workspace, directory, tempName, target, targetSHA256, digest)
	}
	if err := workspace.rootFS.Remove(tempName); err != nil {
		return true, fmt.Errorf("remove replaced target: %w", err)
	}
	return true, nil
}

// reconcileConflict 通过有界交换把被本方换出的并发版本送回目标。
// 若交换期间又出现更新写入者，则继续交换，直到被换出的内容确认是上一步由本方放入的版本为止。
func reconcileConflict(
	ctx context.Context,
	workspace *Workspace,
	directory, tempName, target string,
	installedDigest, candidateDigest string,
) (bool, error) {
	const maxExchanges = 16
	hashCtx := context.WithoutCancel(ctx)
	for attempt := 0; attempt < maxExchanges; attempt++ {
		if err := renameExchange(workspace, directory, tempName, target); err != nil {
			return true, fmt.Errorf("reconcile concurrent target after conflict: %w", err)
		}
		_, displacedDigest, _, err := hashRegularFileFn(hashCtx, workspace.rootFS, tempName, 0)
		if err != nil {
			return true, fmt.Errorf("verify displaced content during conflict reconciliation: %w", err)
		}
		if displacedDigest == installedDigest {
			if err := workspace.rootFS.Remove(tempName); err != nil {
				return false, fmt.Errorf("remove conflict backup: %w", err)
			}
			return false, ErrTargetChanged
		}
		// 目标原本已被更新写入者替换；该版本现在位于临时文件，继续交换把它送回目标。
		installedDigest = candidateDigest
		candidateDigest = displacedDigest
	}
	// 达到上限时目标与临时文件各保留一个完整版本，交给上层按回执不完整处理，绝不删除新内容。
	return true, fmt.Errorf(
		"target changed repeatedly during conflict reconciliation; displaced content preserved at %s",
		tempName,
	)
}

func isTargetExistsError(err error) bool {
	return errors.Is(err, os.ErrExist)
}
