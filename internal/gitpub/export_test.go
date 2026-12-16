package gitpub

// SizeObjects exposes sizeObjects with test limits.
func SizeObjects(workspace, rng string, maxBlob, maxTotal int64) error {
	return sizeObjects(workspace, rng, maxBlob, maxTotal)
}
