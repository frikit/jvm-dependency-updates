def log = new File(basedir, 'build.log').text
[0, 1, 2, 3, 7].each { code ->
    assert new File(basedir, "cwd-${code}").readLines() == [basedir.canonicalPath]
    assert new File(basedir, "args-${code}").readLines() ==
        ['check', basedir.canonicalPath, '--command', 'tool with spaces', '--format', 'markdown']
    assert log.contains("stdout-marker-${code}")
    assert log.contains("stderr-marker-${code}")
}
assert log.contains('updates available')
assert log.contains('jvmup failed (exit 2)')
assert log.contains('jvmup: check incomplete (exit 3)')
assert !log.contains('jvmup failed (exit 3)')
assert log.contains('jvmup failed (exit 7)')
