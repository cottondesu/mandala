package mandala

import (
	"errors"
	"fmt"
	"os"
)

// initPublicationPrefersRename keeps the platform publication order of the
// native no-replace rename ahead of the hard link. It is a variable so that
// tests exercise the fallback from an unsupported rename on every platform.
var initPublicationPrefersRename = preferInitRename

// publishInitState commits the complete temporary file without replacing a
// destination. An unsupported operation may advance to the other atomic
// method. Any other failure ends the attempt and reports the unsupported
// result that led to it alongside its own cause.
func publishInitState(dir *os.Root, name string, temporary os.FileInfo, hooks initHooks) (committed bool, err error) {
	link := hooks.link
	if link == nil {
		link = (*os.Root).Link
	}
	rename := hooks.rename
	if rename == nil {
		rename = renameInitStateNoReplace
	}
	remove := hooks.remove
	if remove == nil {
		remove = (*os.Root).Remove
	}

	type method struct {
		link bool
		run  func() error
	}
	methods := [2]method{
		{link: true, run: func() error { return link(dir, name, "state.json") }},
		{run: func() error { return rename(dir, name, temporary) }},
	}
	if initPublicationPrefersRename {
		methods[0], methods[1] = methods[1], methods[0]
	}

	var unavailable error
	for _, method := range methods {
		err := method.run()
		switch {
		case err == nil:
			if method.link {
				if !sameTemporaryState(dir, name, temporary) {
					return true, errors.New("state was written but the temporary state file could not be removed: temporary state changed after publication")
				}
				if err := remove(dir, name); err != nil {
					return true, fmt.Errorf("state was written but the temporary state file could not be removed: %w", err)
				}
			}
			return true, nil
		case errors.Is(err, os.ErrExist):
			return false, initStateExists(dir.Name())
		case errors.Is(err, errors.ErrUnsupported):
			if unavailable == nil {
				unavailable = err
			} else {
				unavailable = fmt.Errorf("%w; %w", unavailable, err)
			}
		default:
			if unavailable != nil {
				return false, fmt.Errorf("cannot publish state.json without replacing: %v; %w", unavailable, err)
			}
			return false, fmt.Errorf("cannot publish state.json without replacing: %w", err)
		}
	}
	return false, initWithoutAtomicPublication(unavailable)
}

// initWithoutAtomicPublication is the owner decision point for storage that
// supports neither method. The interim candidate reports the cause and leaves
// state unpublished. Direct exclusive writes require separate approval.
func initWithoutAtomicPublication(cause error) error {
	return fmt.Errorf("cannot publish state.json without replacing: %w", cause)
}
