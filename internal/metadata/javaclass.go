package metadata

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// javaClassFile is what jvmup reads of a class file: whether the class is
// public, abstract or an interface, its superclass and interfaces (binary
// names with slashes), and whether it has a public constructor without
// arguments.
type javaClassFile struct {
	public, abstract, iface bool
	super                   string
	interfaces              []string
	publicNoArgs            bool
}

// Class file access flags (JVMS 4.1, 4.6).
const (
	accPublic    = 0x0001
	accInterface = 0x0200
	accAbstract  = 0x0400
)

// errClassFile is a file that is not a class file: without the magic
// number, or cut short. The JVM does not define such a class either
// (ClassFormatError).
var errClassFile = errors.New("not a class file")

// errClassTag is a class file with a constant pool entry jvmup does not
// know, as a later class file version may add: one the JVM may still
// define.
var errClassTag = errors.New("a constant pool entry jvmup does not know")

// readJavaClass reads a class file (JVMS 4): its constant pool, access
// flags, superclass, interfaces and methods.
func readJavaClass(data []byte) (javaClassFile, error) {
	var c javaClassFile
	r := classReader{data: data}
	if r.u4() != 0xCAFEBABE {
		return c, errClassFile
	}
	r.skip(4) // minor, major
	n := int(r.u2())
	utf8 := make(map[int]string, n)
	classes := make(map[int]int, n)
	for i := 1; i < n && r.err == nil; i++ {
		switch tag := r.u1(); tag {
		case 1: // Utf8
			l := int(r.u2())
			utf8[i] = string(r.bytes(l))
		case 7: // Class
			classes[i] = int(r.u2())
		case 8, 16, 19, 20: // String, MethodType, Module, Package
			r.skip(2)
		case 15: // MethodHandle
			r.skip(3)
		case 3, 4, 9, 10, 11, 12, 17, 18: // Integer, Float, the refs, NameAndType, Dynamic, InvokeDynamic
			r.skip(4)
		case 5, 6: // Long, Double: two entries
			r.skip(8)
			i++
		default:
			if r.err != nil {
				// Cut short where a tag should be.
				return c, errClassFile
			}
			return c, errClassTag
		}
	}
	className := func(i int) string { return utf8[classes[i]] }
	flags := r.u2()
	c.public, c.abstract, c.iface = flags&accPublic != 0, flags&accAbstract != 0, flags&accInterface != 0
	r.skip(2) // this_class
	c.super = className(int(r.u2()))
	for range int(r.u2()) {
		c.interfaces = append(c.interfaces, className(int(r.u2())))
	}
	members := func(methods bool) {
		for range int(r.u2()) {
			if r.err != nil {
				return
			}
			access, name, desc := r.u2(), utf8[int(r.u2())], utf8[int(r.u2())]
			if methods && name == "<init>" && desc == "()V" && access&accPublic != 0 {
				c.publicNoArgs = true
			}
			for range int(r.u2()) {
				r.skip(2)
				r.skip(int(r.u4()))
			}
		}
	}
	members(false)
	members(true)
	// The class's attributes, which a file cut short lacks (#153).
	for range int(r.u2()) {
		r.skip(2)
		r.skip(int(r.u4()))
	}
	if r.err != nil {
		return javaClassFile{}, r.err
	}
	return c, nil
}

// classReader reads the big-endian items of a class file.
type classReader struct {
	data []byte
	err  error
}

func (r *classReader) bytes(n int) []byte {
	if r.err != nil || n < 0 || n > len(r.data) {
		r.err = errClassFile
		return nil
	}
	b := r.data[:n]
	r.data = r.data[n:]
	return b
}

func (r *classReader) skip(n int) { r.bytes(n) }

func (r *classReader) u1() byte {
	if b := r.bytes(1); b != nil {
		return b[0]
	}
	return 0
}

func (r *classReader) u2() uint16 {
	if b := r.bytes(2); b != nil {
		return binary.BigEndian.Uint16(b)
	}
	return 0
}

func (r *classReader) u4() uint32 {
	if b := r.bytes(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

// jdkClasses lists the classes of a JDK's runtime image (lib/modules of
// JDK 9 and later, the jimage format of jdk.internal.jimage.BasicImageReader),
// or of Java 8 (java8Classes): their binary names with slashes
// ("java/lang/String"). ok is false when javaHome has neither one jvmup
// can read.
func jdkClasses(javaHome string) (classes map[string]bool, ok bool) {
	if javaHome == "" {
		return nil, false
	}
	f, err := os.Open(filepath.Join(javaHome, "lib", "modules"))
	if err != nil {
		return java8Classes(javaHome)
	}
	defer f.Close()
	// Only the index: the header, the tables, the locations and the
	// strings (the resources follow).
	head := make([]byte, jimageHeader)
	if _, err := io.ReadFull(f, head); err != nil {
		return nil, false
	}
	order, ok := jimageOrder(head)
	if !ok {
		return nil, false
	}
	u4 := func(i int) int64 { return int64(order.Uint32(head[i*4:])) }
	size := jimageHeader + u4(4)*8 + u4(5) + u4(6)
	if st, err := f.Stat(); err != nil || size > st.Size() {
		return nil, false
	}
	data := make([]byte, size)
	if _, err := f.ReadAt(data, 0); err != nil {
		return nil, false
	}
	return readJImage(data)
}

// java8Classes lists the classes of a Java 8 runtime that Maven's class
// realm loads through the system class loader: the jars of its lib folder
// (the boot class path: rt.jar, jsse.jar, jce.jar, charsets.jar and the
// like) and of lib/ext (the extension class loader: sunjce_provider.jar
// and the like). javaHome is the JRE (java.home, with lib/rt.jar) or the
// JDK around it (JAVA_HOME, with jre/lib/rt.jar). ok is false when no jar
// there has java.lang.Object (no rt.jar jvmup can read) (#153).
func java8Classes(javaHome string) (classes map[string]bool, ok bool) {
	lib := filepath.Join(javaHome, "lib")
	if _, err := os.Stat(filepath.Join(lib, "rt.jar")); err != nil {
		lib = filepath.Join(javaHome, "jre", "lib")
	}
	classes = map[string]bool{}
	for _, dir := range []string{lib, filepath.Join(lib, "ext")} {
		jars, _ := filepath.Glob(filepath.Join(dir, "*.jar"))
		for _, jar := range jars {
			z, err := zip.OpenReader(jar)
			if err != nil {
				continue
			}
			for _, f := range z.File {
				if name, ok := strings.CutSuffix(f.Name, ".class"); ok {
					classes[name] = true
				}
			}
			z.Close()
		}
	}
	if !classes["java/lang/Object"] {
		return nil, false
	}
	return classes, true
}

// jimageHeader is the size of a jimage's header.
const jimageHeader = 7 * 4

// jimageOrder is the byte order a jimage's header was written in: that of
// its magic, 0xCAFEDADA.
func jimageOrder(head []byte) (binary.ByteOrder, bool) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		if len(head) >= 4 && order.Uint32(head) == 0xCAFEDADA {
			return order, true
		}
	}
	return nil, false
}

// readJImage reads the class names of a jimage: a header of 7 u4 in the
// byte order of the platform that wrote it (magic 0xCAFEDADA, version,
// flags, resource count, table length, locations size, strings size), the
// redirect and offset tables (table length s4 each), the locations and
// the strings. Each offset leads to a location: attributes of a kind (the
// byte's upper 5 bits; 0 ends) and a big-endian value of the lower 3 bits
// plus 1 bytes; the module, parent, base and extension are offsets into the
// strings, NUL-terminated.
func readJImage(data []byte) (map[string]bool, bool) {
	if len(data) < jimageHeader {
		return nil, false
	}
	order, ok := jimageOrder(data)
	if !ok {
		return nil, false
	}
	u4 := func(i int) uint64 { return uint64(order.Uint32(data[i*4:])) }
	table, locSize, strSize := u4(4), u4(5), u4(6)
	offsets := uint64(jimageHeader) + table*4
	locations := offsets + table*4
	strs := locations + locSize
	if strs+strSize > uint64(len(data)) {
		return nil, false
	}
	loc, str := data[locations:strs], data[strs:strs+strSize]
	text := func(off uint64) (string, bool) {
		if off >= uint64(len(str)) {
			return "", false
		}
		s := str[off:]
		end := 0
		for end < len(s) && s[end] != 0 {
			end++
		}
		return string(s[:end]), true
	}
	const (
		attrModule = 1 + iota
		attrParent
		attrBase
		attrExtension
	)
	classes := map[string]bool{}
	for i := range table {
		off := uint64(order.Uint32(data[offsets+i*4:]))
		var attrs [8]uint64
		for p := off; p < uint64(len(loc)); {
			b := loc[p]
			kind := int(b >> 3)
			if kind == 0 {
				break
			}
			n := uint64(b&7) + 1
			if p+1+n > uint64(len(loc)) {
				return nil, false
			}
			var v uint64
			for _, x := range loc[p+1 : p+1+n] {
				v = v<<8 | uint64(x)
			}
			if kind < len(attrs) {
				attrs[kind] = v
			}
			p += 1 + n
		}
		ext, ok1 := text(attrs[attrExtension])
		parent, ok2 := text(attrs[attrParent])
		base, ok3 := text(attrs[attrBase])
		if !ok1 || !ok2 || !ok3 || ext != "class" || base == "" {
			continue
		}
		name := base
		if parent != "" {
			name = parent + "/" + base
		}
		if !strings.HasPrefix(name, "META-INF/") && base != "module-info" {
			classes[name] = true
		}
	}
	return classes, len(classes) > 0
}
