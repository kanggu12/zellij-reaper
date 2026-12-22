//go:build !linux && !darwin

package repo

// awayMounts is empty where nothing is named after a folder: Windows tells no
// process's directory, so no folder there is looked into.
func awayMounts() map[string]bool { return map[string]bool{} }
