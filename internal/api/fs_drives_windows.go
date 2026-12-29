package api

import "golang.org/x/sys/windows"

func listDrives() (local, network []string) {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil, nil
	}
	for i := range 26 {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		if windows.GetDriveType(p) == windows.DRIVE_REMOTE {
			network = append(network, root)
		} else {
			local = append(local, root)
		}
	}
	return local, network
}
