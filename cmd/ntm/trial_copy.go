package main

import (
	"errors"
	"os"
)

const trialCopyPath = "/mnt/ntm/trials/copy"
const trialCopyID = "trial-copy"

// The deployment must separately bind one new, service-owned trial child RW.
// This option neither mounts paths nor grants DSM/ACL access. The original
// configuration and database schema remain unchanged. The normal private
// staging, held-FD paths, SHA, resume and no-overwrite rules are reused.
func withTrialCopy(cfg config, root string) (config, error) {
	return withTrialCopyPolicy(cfg, root, nil)
}

func withTrialCopyPolicy(cfg config, root string, policy writerACLPolicy) (config, error) {
	if cfg.Discovery == nil || len(cfg.Discovery.Volumes) != 0 || len(cfg.Discovery.MountedShares) != 2 {
		return cfg, errors.New("trial copy requires the two explicitly connected trial shares")
	}
	wanted := map[string]string{"test-main": "/volume1/ntm_p0b", "test-probe": "/volume1/ntm_p0b_probe"}
	for _, mapping := range cfg.Discovery.MountedShares {
		if wanted[mapping.ID] == "" || wanted[mapping.ID] != mapping.DSMPath {
			return cfg, errPath
		}
		delete(wanted, mapping.ID)
	}
	if len(wanted) != 0 {
		return cfg, errPath
	}
	if _, err := realDirectory(root); err != nil {
		return cfg, err
	}
	fd, err := os.Open(root)
	if err != nil {
		return cfg, err
	}
	defer fd.Close()
	if policy == nil && !privateWriterDir(fd) || policy != nil && policy.checkRoot(fd) != nil {
		return cfg, errors.New("trial copy root must be service-owned with no group/other write bits")
	}
	identity, err := directoryIdentity(fd)
	if err != nil {
		return cfg, err
	}
	protected := []string{cfg.StateDir, cfg.TLSKey, cfg.TLSCert, cfg.AdminHashFile, cfg.PeerCA}
	for _, existing := range cfg.Exports {
		if existing.ID == trialCopyID {
			return cfg, errConflict
		}
		protected = append(protected, existing.Path)
	}
	for _, name := range protected {
		other, err := os.Open(name)
		if err != nil {
			return cfg, err
		}
		otherID, idErr := directoryIdentity(other)
		other.Close()
		if idErr != nil || identity == otherID {
			return cfg, errPath
		}
	}
	// Allocate a new slice; the saved/previous config is not mutated by alias.
	cfg.Exports = append(append([]exportConfig{}, cfg.Exports...), exportConfig{
		ID: trialCopyID, Name: "복사 시험 폴더", Path: root, Writable: true, writerACL: policy,
	})
	if err := cfg.validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}
