//go:build !unix && !windows

package main

import "strings"

func establishmentTrust(o *outputDir, repoRoot string, hooks outputSetupHooks) error {
	if err := o.prepareParent(repoRoot, nil); err != nil {
		return err
	}
	return o.mkdirObservedChild(hooks)
}

func splitOutputParent(path string) (anchor, rest string, err error) {
	if !strings.HasPrefix(path, "/") {
		return "", "", errUnsupportedPathForm
	}
	return "/", strings.TrimPrefix(path, "/"), nil
}
