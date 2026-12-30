//go:build !unix

package library

func probeRootMountDevID(dir string) (devID string, distinctFromParent bool, err error) {
	return "", false, nil
}
