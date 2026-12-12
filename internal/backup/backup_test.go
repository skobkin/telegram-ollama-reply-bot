package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Regenerate the golden files after an intentional format change with:
//
//	go test ./internal/backup -run TestGolden -update-golden
//
// Version 1 files must keep decoding forever, so only regenerate when the
// format version is bumped; the old golden files are then kept as well.
var updateGolden = flag.Bool("update-golden", false, "rewrite the golden files in testdata")

const goldenPassphrase = "correct horse battery"

var (
	goldenPayload = []byte(`{"schema":1,"app_version":"golden","global":{"a":"b"}}`)
	goldenSalt    = [saltSize]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	goldenNonce   = [nonceSize]byte{
		21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32,
		33, 34, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44,
	}
)

func TestRoundTripEncrypted(t *testing.T) {
	ctx := context.Background()
	payload := bytes.Repeat([]byte(`{"k":"value"}`), 100)
	file, err := Encode(ctx, payload, "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(file, []byte("value")) {
		t.Fatal("plaintext visible in encrypted file")
	}
	got, enc, err := Decode(ctx, file, "passphrase-1")
	if err != nil || !enc || !bytes.Equal(got, payload) {
		t.Fatalf("Decode = %d bytes, enc=%v, err=%v", len(got), enc, err)
	}
}

func TestRoundTripUnencrypted(t *testing.T) {
	ctx := context.Background()
	payload := []byte(`{"schema":1}`)
	file, err := Encode(ctx, payload, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, pass := range []string{"", "ignored"} {
		got, enc, err := Decode(ctx, file, pass)
		if err != nil || enc || !bytes.Equal(got, payload) {
			t.Fatalf("pass=%q: got %q enc=%v err=%v", pass, got, enc, err)
		}
	}
}

// A backup always carries a payload, so a stream that decodes to nothing is
// refused, encrypted or not.
func TestEmptyPayloadIsCorrupt(t *testing.T) {
	for _, pass := range []string{"", "passphrase-1"} {
		file, err := Encode(context.Background(), nil, pass)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := Decode(context.Background(), file, pass); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("pass=%q: err = %v, want ErrCorrupt", pass, err)
		}
	}
}

func TestEncodeFreshSaltAndNonce(t *testing.T) {
	ctx := context.Background()
	a, err := Encode(ctx, []byte("x"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encode(ctx, []byte("x"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(a[20:60], b[20:60]) {
		t.Fatal("salt and nonce repeated")
	}
}

func TestWrongPassphrase(t *testing.T) {
	ctx := context.Background()
	file, err := Encode(ctx, []byte("secret"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Decode(ctx, file, "passphrase-2"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("err = %v", err)
	}
	if _, enc, err := Decode(ctx, file, ""); !errors.Is(err, ErrPassphraseRequired) || !enc {
		t.Fatalf("enc=%v err = %v", enc, err)
	}
}

func TestTamperedEncryptedFileIsRefused(t *testing.T) {
	ctx := context.Background()
	file, err := Encode(ctx, []byte("secret payload"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	// Header bytes that stay structurally valid (so only the AEAD can catch
	// them) plus ciphertext and tag bytes.
	for _, idx := range []int{
		15,     // t
		18,     // m low byte
		19,     // p (4 -> 5: still valid)
		20, 35, // salt
		36, 59, // nonce
		headerSize,    // first ciphertext byte
		len(file) - 1, // last tag byte
		len(file) / 2,
	} {
		mut := bytes.Clone(file)
		mut[idx] ^= 0x01
		_, _, err := Decode(ctx, mut, "passphrase-1")
		if err == nil {
			t.Fatalf("flip at %d accepted", idx)
		}
		if !errors.Is(err, ErrWrongPassphrase) && !errors.Is(err, ErrBadParams) {
			t.Fatalf("flip at %d: %v", idx, err)
		}
	}
}

func TestFlagBitFlipRefused(t *testing.T) {
	ctx := context.Background()
	file, err := Encode(ctx, []byte("p"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	mut := bytes.Clone(file)
	mut[9] &^= flagEncrypted // claim unencrypted: KDF id still 1
	if _, _, err := Decode(ctx, mut, "passphrase-1"); !errors.Is(err, ErrBadParams) {
		t.Fatalf("err = %v", err)
	}
}

func TestEncryptedBodyWithPatchedHeaderIsAuthenticated(t *testing.T) {
	// Re-labelling the (valid) KDF parameters must fail authentication even
	// though the header parses.
	ctx := context.Background()
	file, err := Encode(ctx, []byte("p"), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	mut := bytes.Clone(file)
	binary.BigEndian.PutUint32(mut[11:15], 2) // t: 3 -> 2
	if _, _, err := Decode(ctx, mut, "passphrase-1"); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("err = %v", err)
	}
}

// buildHeader assembles a header with the given fields for refusal tests.
func buildHeader(version, flags, kdf byte, tc, m uint32, p byte) []byte {
	b := []byte(magic)
	b = append(b, version, flags, kdf)
	b = binary.BigEndian.AppendUint32(b, tc)
	b = binary.BigEndian.AppendUint32(b, m)
	b = append(b, p)
	b = append(b, make([]byte, saltSize+nonceSize)...)

	return b
}

func TestHeaderRefusals(t *testing.T) {
	ctx := context.Background()
	body := bytes.Repeat([]byte{0xAA}, 64)
	withBody := func(h []byte) []byte { return append(h, body...) }

	nonZeroSalt := buildHeader(1, 0, 0, 0, 0, 0)
	nonZeroSalt[20] = 1
	nonZeroNonce := buildHeader(1, 0, 0, 0, 0, 0)
	nonZeroNonce[40] = 1
	wrongMagic := buildHeader(1, 0, 0, 0, 0, 0)
	wrongMagic[0] = 'X'

	tests := []struct {
		name string
		file []byte
		want error
	}{
		{"empty", nil, ErrNotBackup},
		{"short", []byte("TORBKUP"), ErrNotBackup},
		{"wrong magic", wrongMagic, ErrNotBackup},
		{"version 0", buildHeader(0, 0, 0, 0, 0, 0), ErrUnsupportedVersion},
		{"version 2", buildHeader(2, 0, 0, 0, 0, 0), ErrUnsupportedVersion},
		{"unknown flag bit 1", buildHeader(1, 2, 0, 0, 0, 0), ErrBadParams},
		{"unknown flag bit 7", buildHeader(1, 0x81, 1, 3, 65536, 4), ErrBadParams},
		{"unknown kdf id", buildHeader(1, 1, 2, 3, 65536, 4), ErrBadParams},
		{"encrypted without kdf", buildHeader(1, 1, 0, 0, 0, 0), ErrBadParams},
		{"kdf without encrypted flag", buildHeader(1, 0, 1, 3, 65536, 4), ErrBadParams},
		{"unencrypted with t", buildHeader(1, 0, 0, 1, 0, 0), ErrBadParams},
		{"unencrypted with m", buildHeader(1, 0, 0, 0, 1, 0), ErrBadParams},
		{"unencrypted with p", buildHeader(1, 0, 0, 0, 0, 1), ErrBadParams},
		{"unencrypted with salt", nonZeroSalt, ErrBadParams},
		{"unencrypted with nonce", nonZeroNonce, ErrBadParams},
		{"t = 0", buildHeader(1, 1, 1, 0, 65536, 4), ErrBadParams},
		{"t = 11", buildHeader(1, 1, 1, 11, 65536, 4), ErrBadParams},
		{"t = 2^32-1", buildHeader(1, 1, 1, 1<<32-1, 65536, 4), ErrBadParams},
		{"p = 0", buildHeader(1, 1, 1, 3, 65536, 0), ErrBadParams},
		{"p = 9", buildHeader(1, 1, 1, 3, 65536, 9), ErrBadParams},
		{"p = 255", buildHeader(1, 1, 1, 3, 65536, 255), ErrBadParams},
		{"m = 0", buildHeader(1, 1, 1, 3, 0, 4), ErrBadParams},
		{"m < 8p", buildHeader(1, 1, 1, 3, 31, 4), ErrBadParams},
		{"m > 128 MiB", buildHeader(1, 1, 1, 3, 128*1024+1, 4), ErrBadParams},
		{"m = 2^31", buildHeader(1, 1, 1, 3, 1<<31, 4), ErrBadParams},
		{"m = 2^32-1", buildHeader(1, 1, 1, 3, 1<<32-1, 4), ErrBadParams},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.file
			if len(f) >= headerSize {
				f = withBody(f)
			}
			failOnDerive(t)
			_, _, err := Decode(ctx, f, "passphrase-1")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestHeaderBoundsAreAccepted(t *testing.T) {
	// The exact limits parse; the AEAD (not the header check) then rejects
	// the garbage body. m is kept small so no real derivation is slow.
	for _, h := range [][]byte{
		buildHeader(1, 1, 1, 1, 8, 1),
		buildHeader(1, 1, 1, 10, 64, 8),
	} {
		if _, err := parseHeader(append(h, make([]byte, 32)...)); err != nil {
			t.Fatalf("parseHeader: %v", err)
		}
	}
	if _, err := parseHeader(append(buildHeader(1, 1, 1, 3, 128*1024, 4), 0)); err != nil {
		t.Fatalf("max memory: %v", err)
	}
}

func TestTooShortEncryptedBodyDerivesNoKey(t *testing.T) {
	h := buildHeader(1, 1, 1, 3, 64*1024, 4)
	failOnDerive(t)
	_, _, err := Decode(context.Background(), append(h, 1, 2, 3), "passphrase-1")
	if !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("err = %v", err)
	}
}

// failOnDerive swaps the key derivation for one that fails the test, so a
// refusal that must not derive a key is proven by the hook, not by timing.
func failOnDerive(t *testing.T) {
	t.Helper()
	orig := deriveKey
	deriveKey = func(string, *header) []byte {
		t.Error("a key was derived")

		return make([]byte, keySize)
	}
	t.Cleanup(func() { deriveKey = orig })
}

func TestDecodeRefusesOversizeFile(t *testing.T) {
	big := make([]byte, MaxFileSize+1)
	if _, _, err := Decode(context.Background(), big, ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestEncodeRefusesOversize(t *testing.T) {
	if _, err := Encode(context.Background(), make([]byte, MaxPayloadSize+1), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("payload: %v", err)
	}
	// Incompressible data within the payload limit but past the file limit.
	noise := make([]byte, MaxFileSize+4096)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	if _, err := Encode(context.Background(), noise, ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("file: %v", err)
	}
}

// The size check happens before the key derivation, which is the slow part.
func TestEncodeRefusesOversizeBeforeDerivingKey(t *testing.T) {
	noise := make([]byte, MaxFileSize+4096)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	failOnDerive(t)
	if _, err := Encode(context.Background(), noise, "passphrase-1"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

// The encrypted output adds the header and the AEAD tag to the compressed
// stream; the size check counts both, so an exported file always imports.
func TestEncodeSizeCheckCountsOverheadExactly(t *testing.T) {
	orig := deriveKey
	deriveKey = func(string, *header) []byte { return make([]byte, keySize) }
	t.Cleanup(func() { deriveKey = orig })

	// Incompressible payloads whose file size straddles MaxFileSize: find
	// the largest one that fits, then check the next sizes are refused.
	noise := make([]byte, MaxFileSize)
	if _, err := rand.Read(noise); err != nil {
		t.Fatal(err)
	}
	fits := 0
	for n := MaxFileSize - 200; n <= MaxFileSize; n += 8 {
		file, err := Encode(context.Background(), noise[:n], "passphrase-1")
		if err == nil {
			if len(file) > MaxFileSize {
				t.Fatalf("n=%d: produced %d bytes, over the limit", n, len(file))
			}
			fits = n
		} else if !errors.Is(err, ErrTooLarge) {
			t.Fatal(err)
		}
	}
	if fits == 0 || fits == MaxFileSize {
		t.Fatalf("no boundary found (largest fitting payload %d)", fits)
	}
}

func TestMaxPayloadRoundTrips(t *testing.T) {
	payload := make([]byte, MaxPayloadSize)
	file, err := Encode(context.Background(), payload, "")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := Decode(context.Background(), file, "")
	if err != nil || len(got) != MaxPayloadSize {
		t.Fatalf("len %d err %v", len(got), err)
	}
}

// rawPlainFile wraps an arbitrary zstd stream in a valid unencrypted header.
func rawPlainFile(zstdStream []byte) []byte {
	return append(buildHeader(1, 0, 0, 0, 0, 0), zstdStream...)
}

func TestDecompressionBombRefused(t *testing.T) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	zeros := make([]byte, 64<<20)

	// One-shot frame: the content size is declared in the frame header.
	oneShot := rawPlainFile(enc.EncodeAll(zeros, nil))
	if len(oneShot) > MaxFileSize {
		t.Fatalf("bomb file is %d bytes, test needs it under the file limit", len(oneShot))
	}
	if _, _, err := Decode(context.Background(), oneShot, ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("one-shot bomb: %v", err)
	}

	// Streamed frame: no declared content size, only the read limit helps.
	var buf bytes.Buffer
	sw, err := zstd.NewWriter(&buf, zstd.WithEncoderLevel(zstd.SpeedBestCompression))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sw.Write(zeros); err != nil {
		t.Fatal(err)
	}
	if err := sw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Decode(context.Background(), rawPlainFile(buf.Bytes()), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("streamed bomb: %v", err)
	}
}

func TestOversizeWindowRefused(t *testing.T) {
	// A hand-built zstd frame that declares a 64 MiB window (descriptor
	// exponent 16 -> 2^(10+16) bytes) followed by one empty raw last block.
	frame := []byte{0x28, 0xB5, 0x2F, 0xFD, 0x00, 0x80, 0x01, 0x00, 0x00}
	if _, _, err := Decode(context.Background(), rawPlainFile(frame), ""); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestCorruptUnencryptedBody(t *testing.T) {
	file, err := Encode(context.Background(), bytes.Repeat([]byte("hello "), 50), "")
	if err != nil {
		t.Fatal(err)
	}
	mut := bytes.Clone(file)
	mut[len(mut)-1] ^= 0xFF // content checksum
	if _, _, err := Decode(context.Background(), mut, ""); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := Decode(context.Background(), rawPlainFile([]byte("not zstd")), ""); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("garbage: %v", err)
	}
}

func TestTruncatedFiles(t *testing.T) {
	ctx := context.Background()
	plain, err := Encode(ctx, bytes.Repeat([]byte("hello "), 200), "")
	if err != nil {
		t.Fatal(err)
	}
	enc, err := Encode(ctx, bytes.Repeat([]byte("hello "), 200), "passphrase-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{0, 1, 8, 30, headerSize - 1} {
		for name, f := range map[string][]byte{"plain": plain, "enc": enc} {
			if _, _, err := Decode(ctx, f[:n], "passphrase-1"); !errors.Is(err, ErrNotBackup) {
				t.Errorf("%s truncated to %d: %v", name, n, err)
			}
		}
	}
	for _, n := range []int{headerSize, headerSize + 5, len(plain) - 1} {
		if _, _, err := Decode(ctx, plain[:n], ""); err == nil {
			t.Errorf("plain truncated to %d accepted", n)
		}
	}
	for _, n := range []int{headerSize, headerSize + 10, headerSize + 15, len(enc) - 1} {
		if _, _, err := Decode(ctx, enc[:n], "passphrase-1"); !errors.Is(err, ErrWrongPassphrase) {
			t.Errorf("enc truncated to %d: %v", n, err)
		}
	}
}

func TestKDFSlotHonoursContext(t *testing.T) {
	kdfSlot <- struct{}{} // another derivation is running
	defer func() { <-kdfSlot }()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := Encode(ctx, []byte("x"), "passphrase-1")
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("returned before cancel: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Encode did not honour cancellation")
	}

	// Decode honours it as well.
	file := append(buildHeader(1, 1, 1, 3, 64*1024, 4), make([]byte, 32)...)
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, _, err := Decode(cctx, file, "passphrase-1"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Decode err = %v", err)
	}
}

func TestKDFSlotSerializes(t *testing.T) {
	// Two concurrent derivations never overlap.
	orig := deriveKey
	defer func() { deriveKey = orig }()
	var running, peak int32
	var mu = make(chan struct{}, 1)
	deriveKey = func(_ string, _ *header) []byte {
		mu <- struct{}{}
		running++
		if running > peak {
			peak = running
		}
		<-mu
		time.Sleep(20 * time.Millisecond)
		mu <- struct{}{}
		running--
		<-mu

		return make([]byte, keySize)
	}
	done := make(chan struct{}, 2)
	for range 2 {
		go func() {
			_, _ = Encode(context.Background(), []byte("x"), "passphrase-1")
			done <- struct{}{}
		}()
	}
	<-done
	<-done
	if peak != 1 {
		t.Fatalf("peak concurrent derivations = %d", peak)
	}
}

func goldenPaths() (enc, plain string) {
	return filepath.Join("testdata", "v1_encrypted.bin"), filepath.Join("testdata", "v1_plain.bin")
}

// TestGolden decodes the stored files instead of comparing bytes: zstd output
// may change between library versions, but a file written today must always
// stay readable.
func TestGolden(t *testing.T) {
	encPath, plainPath := goldenPaths()
	if *updateGolden {
		encFile, err := encode(context.Background(), goldenPayload, goldenPassphrase, goldenSalt, goldenNonce)
		if err != nil {
			t.Fatal(err)
		}
		plainFile, err := encode(context.Background(), goldenPayload, "", [saltSize]byte{}, [nonceSize]byte{})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(encPath, encFile, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plainPath, plainFile, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	encFile, err := os.ReadFile(encPath) //nolint:gosec // fixed testdata path
	if err != nil {
		t.Fatal(err)
	}
	got, enc, err := Decode(context.Background(), encFile, goldenPassphrase)
	if err != nil || !enc || !bytes.Equal(got, goldenPayload) {
		t.Fatalf("encrypted golden: %q enc=%v err=%v", got, enc, err)
	}
	if !bytes.Equal(encFile[20:60], append(goldenSalt[:], goldenNonce[:]...)) {
		t.Fatal("golden salt/nonce changed")
	}

	plainFile, err := os.ReadFile(plainPath) //nolint:gosec // fixed testdata path
	if err != nil {
		t.Fatal(err)
	}
	got, enc, err = Decode(context.Background(), plainFile, "")
	if err != nil || enc || !bytes.Equal(got, goldenPayload) {
		t.Fatalf("plain golden: %q enc=%v err=%v", got, enc, err)
	}
}

// FuzzDecode feeds arbitrary bytes to Decode: it must never panic, and
// anything it accepts must respect the payload limit. A cheap key derivation
// replaces Argon2 so the fuzzer can reach the AEAD and zstd paths quickly.
func FuzzDecode(f *testing.F) {
	orig := deriveKey
	deriveKey = func(p string, h *header) []byte {
		sum := sha256.Sum256(append([]byte(p), h.salt[:]...))

		return sum[:]
	}
	f.Cleanup(func() { deriveKey = orig })

	ctx := context.Background()
	if plain, err := os.ReadFile(filepath.Join("testdata", "v1_plain.bin")); err == nil {
		f.Add(plain)
	}
	if enc, err := os.ReadFile(filepath.Join("testdata", "v1_encrypted.bin")); err == nil {
		f.Add(enc)
	}
	if file, err := encode(ctx, goldenPayload, "fuzz-pass", goldenSalt, goldenNonce); err == nil {
		f.Add(file) // decodes under the cheap KDF with "fuzz-pass"
	}
	f.Add(buildHeader(1, 1, 1, 3, 1<<31, 4))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, data []byte) {
		for _, pass := range []string{"", "fuzz-pass"} {
			payload, _, err := Decode(ctx, data, pass)
			if err == nil && len(payload) > MaxPayloadSize {
				t.Fatalf("accepted %d-byte payload", len(payload))
			}
		}
	})
}
