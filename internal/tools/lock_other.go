//go:build !linux && !darwin

package tools

import "context"

func lockTargetDirectory(ctx context.Context, _ *Workspace, _ string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return func() {}, nil
}
