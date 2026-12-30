//go:build !windows

package main

import "os"

func (o *outputDir) mkdirObservedChild(hooks outputSetupHooks) error {
	if err := o.parent.Mkdir(o.base, evidenceDirPerm); err != nil {
		return o.mkdirError(err)
	}
	// Mkdir returns no handle on this platform. The identity observation is
	// meaningful only under the platform's pre-creation parent policy.
	created, err := o.parent.Lstat(o.base)
	if err != nil {
		return rootedPathError(err, "lstat", o.path)
	}
	if hooks.afterMkdir != nil {
		if err := hooks.afterMkdir(o.parent, o.base); err != nil {
			return err
		}
	}
	return o.openChild(created)
}

func isRealDirectory(info os.FileInfo) bool {
	return info.IsDir()
}
