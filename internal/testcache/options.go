package testcache

// WithoutProperties drops the JVM options that set one of properties
// ("-Dname=") from opts, an environment variable's JVM options: each whole
// argument as the JVM and Gradle's start scripts split them (quotes group,
// as in "-Da=b  c"), the other arguments kept as written. With none to drop,
// opts is returned unchanged.
func WithoutProperties(opts string, properties ...string) string {
	return withoutProperties(opts, properties)
}
