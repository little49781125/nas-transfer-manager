package main

import "os"

// writerACLPolicy can only be constructed by this application. It is never
// deserialized from node.json or accepted from an HTTP/peer request. The normal
// POSIX policy stays unchanged for all other exports and private app state.
type writerACLPolicy interface {
	checkRoot(*os.File) error
	check(*os.File, bool) error
}

func (e *export) privateWriterDirectory(file *os.File) bool {
	if e.cfg.writerACL != nil {
		return e.cfg.writerACL.check(file, true) == nil
	}
	return privateWriterDir(file)
}

func (e *export) privateStageDirectory(file *os.File) bool {
	if e.cfg.writerACL != nil {
		return e.cfg.writerACL.check(file, true) == nil
	}
	info, err := file.Stat()
	return err == nil && privateWriterDir(file) && privateMode(info)
}

func (e *export) privateStageFile(file *os.File) bool {
	if e.cfg.writerACL != nil {
		return e.cfg.writerACL.check(file, false) == nil
	}
	info, err := file.Stat()
	return err == nil && privateMode(info)
}
