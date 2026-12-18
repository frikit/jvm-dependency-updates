package metadata

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// testClass describes a class file for classFile.
type testClass struct {
	name, super  string // binary names with slashes
	flags        uint16
	interfaces   []string
	publicNoArgs bool // a public constructor without arguments
	otherCtor    bool // a constructor that takes an argument
}

// classFile writes the class file of c: a constant pool with the names it
// needs (and a Long, which takes two entries), no fields, the
// constructors c asks for, each with an empty Code attribute.
func classFile(c testClass) []byte {
	var pool bytes.Buffer
	count := 1
	utf8 := func(s string) uint16 {
		pool.WriteByte(1)
		binary.Write(&pool, binary.BigEndian, uint16(len(s)))
		pool.WriteString(s)
		count++
		return uint16(count - 1)
	}
	class := func(name string) uint16 {
		n := utf8(name)
		pool.WriteByte(7)
		binary.Write(&pool, binary.BigEndian, n)
		count++
		return uint16(count - 1)
	}
	pool.WriteByte(5) // a Long
	binary.Write(&pool, binary.BigEndian, int64(1))
	count += 2
	this := class(c.name)
	var super uint16
	if c.super != "" {
		super = class(c.super)
	}
	var ifaces []uint16
	for _, i := range c.interfaces {
		ifaces = append(ifaces, class(i))
	}
	initName, code := utf8("<init>"), utf8("Code")
	noArgs, oneArg := utf8("()V"), utf8("(Ljava/lang/String;)V")
	var b bytes.Buffer
	w := func(v any) { binary.Write(&b, binary.BigEndian, v) }
	w(uint32(0xCAFEBABE))
	w(uint16(0))
	w(uint16(52))
	w(uint16(count))
	b.Write(pool.Bytes())
	w(c.flags)
	w(this)
	w(super)
	w(uint16(len(ifaces)))
	for _, i := range ifaces {
		w(i)
	}
	w(uint16(0)) // fields
	var methods [][2]uint16
	if c.publicNoArgs {
		methods = append(methods, [2]uint16{accPublic, noArgs})
	}
	if c.otherCtor {
		methods = append(methods, [2]uint16{accPublic, oneArg})
	}
	w(uint16(len(methods)))
	for _, m := range methods {
		w(m[0])
		w(initName)
		w(m[1])
		w(uint16(1)) // attributes
		w(code)
		w(uint32(2))
		w(uint16(0))
	}
	w(uint16(0)) // class attributes
	return b.Bytes()
}

// writeClassJar writes a jar with these classes at file.
func writeClassJar(t *testing.T, file string, classes ...testClass) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, c := range classes {
		f, err := z.Create(c.name + ".class")
		if err != nil {
			t.Fatal(err)
		}
		f.Write(classFile(c))
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadJavaClass(t *testing.T) {
	c, err := readJavaClass(classFile(testClass{name: "com/example/H", super: "com/example/Base", flags: accPublic | accAbstract,
		interfaces: []string{"a/I", "b/J"}, publicNoArgs: true, otherCtor: true}))
	if err != nil || !c.public || !c.abstract || c.iface || c.super != "com/example/Base" || len(c.interfaces) != 2 || c.interfaces[1] != "b/J" || !c.publicNoArgs {
		t.Errorf("%+v %v", c, err)
	}
	c, err = readJavaClass(classFile(testClass{name: "x/Y", super: "java/lang/Object", otherCtor: true}))
	if err != nil || c.public || c.publicNoArgs {
		t.Errorf("%+v %v", c, err)
	}
	whole := classFile(testClass{name: "x/Y", publicNoArgs: true})
	// Cut before a constant pool tag, and before the class's attributes.
	for _, data := range [][]byte{nil, []byte("PK"), classFile(testClass{name: "x/Y"})[:20], {0xCA, 0xFE, 0xBA, 0xBE, 0, 0, 0, 52, 0, 2}, whole[:len(whole)-2]} {
		if _, err := readJavaClass(data); err != errClassFile {
			t.Errorf("%q: %v", data, err)
		}
	}
	if _, err := readJavaClass([]byte{0xCA, 0xFE, 0xBA, 0xBE, 0, 0, 0, 52, 0, 2, 99}); err != errClassTag {
		t.Errorf("an unknown constant pool entry: %v", err)
	}
}

// jimage writes a runtime image index with these resources
// (module/parent/base.extension) in that byte order.
func jimage(order binary.ByteOrder, resources ...[4]string) []byte {
	strs := []byte{0}
	str := func(s string) uint64 {
		if s == "" {
			return 0
		}
		off := uint64(len(strs))
		strs = append(append(strs, s...), 0)
		return off
	}
	var locs []byte
	var offsets []uint32
	for _, r := range resources {
		offsets = append(offsets, uint32(len(locs)))
		for kind, s := range r {
			v := str(s)
			if v == 0 {
				continue
			}
			var be [8]byte
			binary.BigEndian.PutUint64(be[:], v)
			n := 8
			for n > 1 && be[8-n] == 0 {
				n--
			}
			locs = append(locs, byte((kind+1)<<3|(n-1)))
			locs = append(locs, be[8-n:]...)
		}
		locs = append(locs, 0)
	}
	var b bytes.Buffer
	w := func(v any) { binary.Write(&b, order, v) }
	for _, v := range []uint32{0xCAFEDADA, 1 << 16, 0, uint32(len(resources)), uint32(len(resources)), uint32(len(locs)), uint32(len(strs))} {
		w(v)
	}
	for range resources {
		w(int32(0))
	}
	for _, o := range offsets {
		w(o)
	}
	b.Write(locs)
	b.Write(strs)
	b.WriteString("the resources")
	return b.Bytes()
}

func TestJDKClasses(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		home := t.TempDir()
		writeFiles(t, home, map[string]string{"lib/modules": string(jimage(order,
			[4]string{"java.base", "java/lang", "String", "class"},
			[4]string{"java.base", "", "module-info", "class"},
			[4]string{"java.base", "java/lang", "uniName", "dat"},
			[4]string{"", "", "packages.offsets", ""},
		))})
		classes, ok := jdkClasses(home)
		if !ok || len(classes) != 1 || !classes["java/lang/String"] {
			t.Errorf("%v: %v %v", order, classes, ok)
		}
	}
	for name, data := range map[string][]byte{"no image": nil, "not an image": []byte("PK\x03\x04 and more bytes than a header"),
		"cut": jimage(binary.LittleEndian, [4]string{"m", "p", "C", "class"})[:40]} {
		home := t.TempDir()
		if data != nil {
			writeFiles(t, home, map[string]string{"lib/modules": string(data)})
		}
		if _, ok := jdkClasses(home); ok {
			t.Errorf("%s: read", name)
		}
	}
	if _, ok := jdkClasses(""); ok {
		t.Error("no java.home")
	}
	// The JDK the tests run with, when JAVA_HOME names one (Java 8 too).
	if home := os.Getenv("JAVA_HOME"); home != "" {
		if classes, ok := jdkClasses(home); ok {
			if !classes["java/lang/String"] || !classes["javax/net/ssl/SSLException"] || !classes["javax/crypto/Cipher"] || classes["javax/net/ssl/Missing"] {
				t.Errorf("%s: %d classes", home, len(classes))
			}
		} else if _, err := os.Stat(filepath.Join(home, "lib", "modules")); err == nil {
			t.Errorf("%s: not read", home)
		}
	}
}

// Java 8 has no lib/modules: its classes are those of the jars of its
// lib folder (the boot class path) and lib/ext, under the JRE that
// java.home names or the JDK around it (#153).
func TestJava8Classes(t *testing.T) {
	jdk := t.TempDir()
	object := testClass{name: "java/lang/Object", flags: accPublic}
	writeClassJar(t, filepath.Join(jdk, "jre", "lib", "rt.jar"), object, testClass{name: "javax/net/ssl/SSLException", super: "java/io/IOException"})
	writeClassJar(t, filepath.Join(jdk, "jre", "lib", "jce.jar"), testClass{name: "javax/crypto/Cipher", super: "java/lang/Object"})
	writeClassJar(t, filepath.Join(jdk, "jre", "lib", "ext", "sunjce_provider.jar"), testClass{name: "com/sun/crypto/provider/AESCipher", super: "java/lang/Object"})
	writeClassJar(t, filepath.Join(jdk, "lib", "tools.jar"), testClass{name: "com/sun/tools/javac/Main", super: "java/lang/Object"})
	writeFiles(t, jdk, map[string]string{"jre/lib/broken.jar": "PK", "jre/lib/resources.jar.txt": ""})
	for _, home := range []string{jdk, filepath.Join(jdk, "jre")} {
		classes, ok := jdkClasses(home)
		if !ok || !classes["javax/net/ssl/SSLException"] || !classes["javax/crypto/Cipher"] || !classes["com/sun/crypto/provider/AESCipher"] ||
			classes["com/sun/tools/javac/Main"] || classes["javax/net/ssl/Missing"] {
			t.Errorf("%s: %v %v", home, classes, ok)
		}
	}
	empty := t.TempDir()
	writeClassJar(t, filepath.Join(empty, "jre", "lib", "jce.jar"), testClass{name: "javax/crypto/Cipher", super: "java/lang/Object"})
	writeFiles(t, empty, map[string]string{"jre/lib/rt.jar": "not a jar"})
	if _, ok := jdkClasses(empty); ok {
		t.Error("an rt.jar jvmup cannot read: read")
	}
}
