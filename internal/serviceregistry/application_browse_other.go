//go:build !linux

package serviceregistry

import (
	"context"
	"os"

	"golang.org/x/sys/unix"
)

func applicationBrowseMountID(fd int) (uint64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return 0, applicationError("browse.mount_identity_unavailable")
	}
	return uint64(st.Dev), nil
}

func (ApplicationHelperClient) Browse(context.Context, ApplicationBrowseRequest) (ApplicationBrowseReceipt, error) {
	return ApplicationBrowseReceipt{}, applicationError("helper.linux_required")
}
func (ApplicationHelperClient) ReadBrowse(context.Context, ApplicationBrowseRead) (ApplicationBrowseResult, error) {
	return ApplicationBrowseResult{}, applicationError("helper.linux_required")
}
func (ApplicationHelperClient) OpenBrowse(context.Context, ApplicationBrowseRead) (*os.File, ApplicationBrowseRoot, error) {
	return nil, ApplicationBrowseRoot{}, applicationError("helper.linux_required")
}
