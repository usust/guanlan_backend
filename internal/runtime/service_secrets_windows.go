package runtime

import (
	"os"

	"golang.org/x/sys/windows"
)

// Windows uses the root-confined open and subsequent file identity check.
const secretReadFlags = 0

func singleSecretLink(f *os.File, _ os.FileInfo) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1
}
