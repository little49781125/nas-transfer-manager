package main

import (
	"context"
	"errors"
	"os"
)

var errReadOnlyDirectory = errors.New("directory is on a read-only filesystem")

// This advisory snapshot is not a grant. Every operation still validates its
// current directory/stage and lets the kernel decide the actual file operation.
// No probe file is created and no permission, ACL or saved config is changed.
type destinationReadiness struct {
	State string `json:"state"`
}

func (e *export) destinationReadiness(ctx context.Context, path string, listed *os.File) *destinationReadiness {
	result := &destinationReadiness{State: "unavailable"}
	if ctx.Err() != nil || e.revoked.Load() || listed == nil {
		return result
	}
	if !e.cfg.Writable {
		result.State = "read_only"
		return result
	}
	expected, err := directoryIdentity(listed)
	if err != nil {
		return result
	}
	dir, _, err := e.targetDirectoryContext(ctx, path, expected)
	if err != nil {
		result.State = "permissions"
		return result
	}
	defer dir.Close()
	if err := directoryWriteAccess(dir); err != nil {
		result.State = "permissions"
		if errors.Is(err, errReadOnlyDirectory) {
			result.State = "read_only"
		}
		return result
	}
	stage, err := e.open(stageDir, true)
	if err != nil {
		result.State = "staging"
		return result
	}
	defer stage.Close()
	if !e.privateStageDirectory(stage) || directoryWriteAccess(stage) != nil {
		result.State = "staging"
		return result
	}
	// Recheck the held listing binding and policy after examining the stage.
	current, _, err := e.targetDirectoryContext(ctx, path, expected)
	if err != nil {
		return result
	}
	current.Close()
	result.State = "ready"
	return result
}
