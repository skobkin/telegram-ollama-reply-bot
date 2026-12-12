package historyd

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"regexp"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	historydv1 "telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1"
	"telegram-ollama-reply-bot/internal/historyd/gen/historyd/v1/historydv1connect"
)

const goldenMismatch = "the .proto changed (or protobuf-go was upgraded and serialises differently): " +
	"if the wire contract changed, bump ProtocolVersion and append a line to testdata/descriptor.sha256; " +
	"otherwise investigate the library upgrade"

// The generated packages register their files in protoregistry.GlobalFiles;
// referencing them keeps both linked into the test binary.
var (
	_ = historydv1.File_historyd_v1_system_proto
	_ = historydv1connect.HistoryServiceName
)

func TestProtocolVersionIsOne(t *testing.T) {
	if ProtocolVersion != 1 {
		t.Fatalf("ProtocolVersion = %d, want 1", ProtocolVersion)
	}
}

func TestProtocolDescriptorGolden(t *testing.T) {
	got := descriptorHash(t)

	want, last := goldenHashes(t)
	wantHash, ok := want[ProtocolVersion]
	if !ok {
		t.Fatalf("testdata/descriptor.sha256 has no line for protocol version %d (hash %s): %s",
			ProtocolVersion, got, goldenMismatch)
	}
	if last != ProtocolVersion {
		t.Fatalf("the last line of testdata/descriptor.sha256 is for version %d, want %d: lines are append-only",
			last, ProtocolVersion)
	}
	if got != wantHash {
		t.Fatalf("descriptor hash %s, golden %s for version %d: %s", got, wantHash, ProtocolVersion, goldenMismatch)
	}
}

// descriptorHash is the SHA-256 of the deterministic serialisation of every
// historyd.v1 file descriptor, concatenated in path order.
func descriptorHash(t *testing.T) string {
	t.Helper()

	var files []protoreflect.FileDescriptor
	protoregistry.GlobalFiles.RangeFilesByPackage("historyd.v1", func(fd protoreflect.FileDescriptor) bool {
		files = append(files, fd)

		return true
	})
	if len(files) != 3 {
		t.Fatalf("found %d historyd.v1 files, want 3 (system, history, image_cache): adding or removing a "+
			"proto file changes the wire contract, so bump ProtocolVersion, update this count and append a "+
			"line to testdata/descriptor.sha256", len(files))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path() < files[j].Path() })

	h := sha256.New()
	marshal := proto.MarshalOptions{Deterministic: true}
	for _, fd := range files {
		b, err := marshal.Marshal(protodesc.ToFileDescriptorProto(fd))
		if err != nil {
			t.Fatalf("marshal %s: %v", fd.Path(), err)
		}
		h.Write(b)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// goldenHashes parses testdata/descriptor.sha256: one "<version> <sha256>" line
// per protocol version, append-only. It returns the hashes by version and the
// version on the last line.
func goldenHashes(t *testing.T) (map[int]string, int) {
	t.Helper()

	f, err := os.Open("testdata/descriptor.sha256")
	if err != nil {
		t.Fatalf("open golden file: %v", err)
	}
	defer f.Close()

	hashes := map[int]string{}
	last := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("malformed golden line %q, want \"<version> <sha256>\"", line)
		}
		version, err := strconv.Atoi(fields[0])
		if err != nil {
			t.Fatalf("malformed golden version in %q: %v", line, err)
		}
		if _, dup := hashes[version]; dup {
			t.Fatalf("golden file has two lines for version %d", version)
		}
		hashes[version] = fields[1]
		last = version
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("read golden file: %v", err)
	}

	return hashes, last
}

// TestGeneratorPinsMatchGoMod keeps the protoc plugins pinned in buf.gen.yaml
// at the runtime versions in go.mod, so regenerated code matches the library
// it runs against.
func TestGeneratorPinsMatchGoMod(t *testing.T) {
	cfg, err := os.ReadFile("../../buf.gen.yaml")
	if err != nil {
		t.Fatalf("read buf.gen.yaml: %v", err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("no build info")
	}
	linked := map[string]string{}
	for _, dep := range info.Deps {
		linked[dep.Path] = dep.Version
	}

	for module, plugin := range map[string]string{
		"google.golang.org/protobuf": "google.golang.org/protobuf/cmd/protoc-gen-go",
		"connectrpc.com/connect":     "connectrpc.com/connect/cmd/protoc-gen-connect-go",
	} {
		m := regexp.MustCompile(regexp.QuoteMeta(plugin) + `@(\S+?)"`).FindSubmatch(cfg)
		if m == nil {
			t.Errorf("buf.gen.yaml does not run %s@<version>", plugin)

			continue
		}
		if got, want := string(m[1]), linked[module]; got != want {
			t.Errorf("buf.gen.yaml pins %s@%s, go.mod has %s %s", plugin, got, module, want)
		}
	}
}
