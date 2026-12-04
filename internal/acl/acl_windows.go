//go:build windows

// Package acl locks down the node's data folder.
package acl

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

const (
	// DataDirSDDL is the data folder's DACL: protected (no inherited ACEs),
	// SYSTEM and Administrators only, inherited by every child (the private
	// keys live there).
	DataDirSDDL = "D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	// ConfigSDDL is config.json's own protected DACL: it holds no secrets and
	// must stay readable by Users so a normal console finds the control pipe.
	ConfigSDDL = "D:PAI(A;;FA;;;SY)(A;;FA;;;BA)(A;;FR;;;BU)"

	configFile = "config.json"
)

// SecureDataDir applies DataDirSDDL to dir (propagating to existing children)
// and ConfigSDDL to dir\config.json if it exists. It is idempotent.
func SecureDataDir(dir string) error {
	return applyDataDirSDDL(dir, DataDirSDDL, ConfigSDDL)
}

// applyDataDirSDDL is SecureDataDir with the descriptors injectable, so tests
// can add the running user's ACE and not lock themselves out of a temp dir.
func applyDataDirSDDL(dir, dirSDDL, cfgSDDL string) error {
	if err := setDACL(dir, dirSDDL); err != nil {
		return fmt.Errorf("secure %s: %w", dir, err)
	}
	cfg := filepath.Join(dir, configFile)
	if _, err := os.Stat(cfg); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("secure %s: %w", cfg, err)
	}
	// Applied after the folder so the folder's propagation does not
	// overwrite it; it is protected, so it is not re-inherited later.
	if err := setDACL(cfg, cfgSDDL); err != nil {
		return fmt.Errorf("secure %s: %w", cfg, err)
	}
	return nil
}

func setDACL(path, sddl string) error {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION)
	if ctrl, _, err := sd.Control(); err == nil && ctrl&windows.SE_DACL_PROTECTED != 0 {
		info |= windows.PROTECTED_DACL_SECURITY_INFORMATION
	} else {
		info |= windows.UNPROTECTED_DACL_SECURITY_INFORMATION
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil)
}
