package main

import (
	"errors"
	"path/filepath"
	"strings"
)

func parseAdditionalReadOnlyShare(value string) (discoveryVolume, error) {
	parts := strings.Split(value, "|")
	if len(parts) != 3 || !ident.MatchString(parts[0]) || !filepath.IsAbs(parts[1]) || !validDSMSharePath(parts[2]) {
		return discoveryVolume{}, errors.New("invalid extra share mapping")
	}
	return discoveryVolume{ID: parts[0], Path: parts[1], DSMPath: parts[2]}, nil
}

// Extra mappings are deployment inputs, not persisted configuration and not
// grants. The operator must supply the corresponding read-only bind mounts;
// discovery still requires an explicit GUI approval for every share.
func withAdditionalReadOnlyShares(cfg config, shares []discoveryVolume, verify func(string) error) (config, error) {
	if verify == nil || len(shares) == 0 || len(shares) > 64 {
		return cfg, errors.New("extra shares require verified scoped mappings")
	}
	next := cfg
	discovery := discoveryConfig{mountedOnly: true}
	if cfg.Discovery != nil {
		discovery = *cfg.Discovery
	}
	discovery.MountedShares = append(append([]discoveryVolume(nil), discovery.MountedShares...), shares...)
	next.Discovery = &discovery
	if err := next.validate(); err != nil {
		return cfg, err
	}
	protected := []string{cfg.StateDir, cfg.AdminHashFile, cfg.TLSCert, cfg.TLSKey, cfg.PeerCA, cfg.configFile, discovery.CAFile}
	for _, item := range cfg.Exports {
		protected = append(protected, item.Path)
	}
	for _, mapping := range shares {
		for _, item := range protected {
			if item != "" && (contains(mapping.Path, item) || contains(item, mapping.Path)) {
				return cfg, errors.New("extra share overlaps an existing export or private data")
			}
		}
		// Directory identity is checked again when the user approves a share.
		// No files or permissions are changed by this validation.
		if !filepath.IsAbs(mapping.Path) {
			return cfg, errPath
		}
		if err := verify(mapping.Path); err != nil {
			return cfg, err
		}
	}
	return next, nil
}
