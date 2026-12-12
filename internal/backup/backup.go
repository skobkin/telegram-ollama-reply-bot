// Package backup implements the encrypted settings backup file format used by
// the web admin export and import pages (issue #242).
//
// The package is a pure codec: it turns an opaque payload (the JSON snapshot
// built elsewhere) into a file and back. It knows nothing about adminconfig or
// the web layer.
//
// # File format, version 1
//
// A file is a fixed 60-byte header followed by the body. All integers are
// big-endian.
//
//	offset size field
//	     0    8 magic "TORBKUP\x00"
//	     8    1 format version (1)
//	     9    1 flags (bit0 = encrypted; every other bit must be 0)
//	    10    1 KDF id (0 = none, 1 = Argon2id)
//	    11    4 t, Argon2id time cost
//	    15    4 m, Argon2id memory in KiB
//	    19    1 p, Argon2id parallelism
//	    20   16 salt
//	    36   24 nonce
//	    60    … body
//
// The payload is compressed with zstd (level 19, 4 MiB window, content
// checksum on) first, then optionally encrypted, so compression stays
// effective.
//
// Encrypted body (flag bit0 set, KDF id 1): XChaCha20-Poly1305 Seal of the
// zstd stream with the whole 60-byte header as associated data, so a changed
// header byte (including the KDF parameters or the flags) fails
// authentication. The 32-byte key is Argon2id(passphrase, salt, t=3,
// m=64 MiB, p=4). The writer always uses those parameters; the reader accepts
// any parameters inside the bounds below so the format can be tuned later.
//
// Unencrypted body (flag clear, KDF id 0): the zstd stream itself. The
// t, m, p, salt and nonce header fields are all zero.
//
// # Reading untrusted files
//
// Decode validates every header field before it allocates anything or derives
// a key: the magic, the version, the flags, the KDF id, the flag/KDF
// consistency, the Argon2id bounds (t 1..10, p 1..8, 8*p <= m <= 128 MiB, in
// KiB) and the all-zero fields of an unencrypted file. Files over MaxFileSize
// are refused up front, and the decompressed payload is bounded by
// MaxPayloadSize (decoder memory and window limits plus a hard read limit),
// so a decompression bomb is refused with ErrTooLarge.
//
// The zstd content checksum of an unencrypted file guards against accidental
// corruption only: anyone who can edit the file can recompute it. Only an
// encrypted file is authenticated.
//
// An authentication failure is reported as ErrWrongPassphrase whether the
// passphrase is wrong or the file was tampered with or truncated; the two are
// deliberately indistinguishable.
//
// At most one key derivation runs at a time process-wide; waiting for the slot
// honours the context.
//
// # Passphrases
//
// The passphrase is user input. It is used as raw bytes (no normalization),
// never logged, never stored and never echoed back. It is intentionally not
// registered in the secret scrubber (internal/app/scrubbing.go): that registry
// holds configuration values, and this value never enters configuration or an
// error message. The minimum length is a UI policy and is not enforced here.
package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/klauspost/compress/zstd"
	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// MaxFileSize is the largest backup file Encode produces and Decode
	// accepts: 960 KiB, which leaves room for multipart overhead under the
	// 1 MiB listener body limit.
	MaxFileSize = 960 * 1024
	// MaxPayloadSize is the largest decompressed payload Encode accepts and
	// Decode returns: 4 MiB.
	MaxPayloadSize = 4 * 1024 * 1024
)

const (
	magic         = "TORBKUP\x00"
	formatVersion = 1

	flagEncrypted byte = 1 << 0
	knownFlags         = flagEncrypted

	kdfNone     byte = 0
	kdfArgon2id byte = 1

	saltSize   = 16
	nonceSize  = chacha20poly1305.NonceSizeX
	keySize    = chacha20poly1305.KeySize
	headerSize = len(magic) + 1 + 1 + 1 + 4 + 4 + 1 + saltSize + nonceSize

	// Parameters the writer uses.
	writeTime        uint32 = 3
	writeMemoryKiB   uint32 = 64 * 1024
	writeParallelism uint8  = 4

	// Bounds the reader accepts.
	minTime        = 1
	maxTime        = 10
	minParallelism = 1
	maxParallelism = 8
	maxMemoryKiB   = 128 * 1024
	minMemoryPerP  = 8 // Argon2 requires m >= 8*p KiB.
)

// Typed errors. Callers match them with errors.Is.
var (
	// ErrNotBackup means the data is not a backup file: the magic is wrong or
	// the file is shorter than a header (a truncated file is folded in here).
	ErrNotBackup = errors.New("backup: not a backup file")
	// ErrUnsupportedVersion means the file uses a format version this build
	// does not read.
	ErrUnsupportedVersion = errors.New("backup: unsupported format version")
	// ErrBadParams means the header holds unknown flags or KDF ids, an
	// inconsistent combination, or parameters outside the accepted bounds.
	ErrBadParams = errors.New("backup: invalid header parameters")
	// ErrPassphraseRequired means the file is encrypted and no passphrase
	// was given.
	ErrPassphraseRequired = errors.New("backup: passphrase required")
	// ErrWrongPassphrase means authentication failed: the passphrase is wrong
	// or the file is corrupted or tampered with. The two are indistinguishable
	// by design.
	ErrWrongPassphrase = errors.New("backup: wrong passphrase or corrupted file")
	// ErrTooLarge means the file or the decompressed payload exceeds the
	// limits.
	ErrTooLarge = errors.New("backup: too large")
	// ErrCorrupt means an unencrypted body (or an authenticated one) is not a
	// valid zstd stream.
	ErrCorrupt = errors.New("backup: corrupted file")
)

// header is the parsed, validated fixed header.
type header struct {
	flags  byte
	kdfID  byte
	t, m   uint32
	p      uint8
	salt   [saltSize]byte
	nonce  [nonceSize]byte
	rawAAD []byte // the exact header bytes, used as associated data
}

func (h *header) encrypted() bool { return h.flags&flagEncrypted != 0 }

func (h *header) marshal() []byte {
	b := make([]byte, 0, headerSize)
	b = append(b, magic...)
	b = append(b, formatVersion, h.flags, h.kdfID)
	b = binary.BigEndian.AppendUint32(b, h.t)
	b = binary.BigEndian.AppendUint32(b, h.m)
	b = append(b, h.p)
	b = append(b, h.salt[:]...)
	b = append(b, h.nonce[:]...)

	return b
}

// parseHeader validates every header field. It allocates nothing beyond the
// small header struct and derives nothing.
func parseHeader(file []byte) (*header, error) {
	if len(file) < headerSize || string(file[:len(magic)]) != magic {
		return nil, ErrNotBackup
	}
	b := file[len(magic):]
	if b[0] != formatVersion {
		return nil, ErrUnsupportedVersion
	}
	h := &header{flags: b[1], kdfID: b[2]}
	h.t = binary.BigEndian.Uint32(b[3:7])
	h.m = binary.BigEndian.Uint32(b[7:11])
	h.p = b[11]
	copy(h.salt[:], b[12:12+saltSize])
	copy(h.nonce[:], b[12+saltSize:12+saltSize+nonceSize])
	h.rawAAD = file[:headerSize]

	if h.flags&^knownFlags != 0 {
		return nil, fmt.Errorf("%w: unknown flags", ErrBadParams)
	}
	switch h.kdfID {
	case kdfNone:
		if h.encrypted() {
			return nil, fmt.Errorf("%w: encrypted without a KDF", ErrBadParams)
		}
		if h.t != 0 || h.m != 0 || h.p != 0 || h.salt != [saltSize]byte{} || h.nonce != [nonceSize]byte{} {
			return nil, fmt.Errorf("%w: unencrypted file with crypto fields", ErrBadParams)
		}
	case kdfArgon2id:
		if !h.encrypted() {
			return nil, fmt.Errorf("%w: KDF on an unencrypted file", ErrBadParams)
		}
		// argon2.IDKey panics on t < 1 or p < 1 (checked in
		// golang.org/x/crypto/argon2 deriveKey), so these lower bounds are a
		// safety requirement, not just policy.
		if h.t < minTime || h.t > maxTime {
			return nil, fmt.Errorf("%w: time cost", ErrBadParams)
		}
		if h.p < minParallelism || h.p > maxParallelism {
			return nil, fmt.Errorf("%w: parallelism", ErrBadParams)
		}
		if h.m < minMemoryPerP*uint32(h.p) || h.m > maxMemoryKiB {
			return nil, fmt.Errorf("%w: memory", ErrBadParams)
		}
	default:
		return nil, fmt.Errorf("%w: unknown KDF", ErrBadParams)
	}

	return h, nil
}

// kdfSlot is the process-wide one-key-derivation-at-a-time semaphore.
var kdfSlot = make(chan struct{}, 1)

// deriveKey derives the AEAD key. It is a variable so fuzz tests can swap in
// a cheap function.
var deriveKey = func(passphrase string, h *header) []byte {
	return argon2.IDKey([]byte(passphrase), h.salt[:], h.t, h.m, h.p, keySize)
}

// derive runs one key derivation under the process-wide slot, honouring ctx
// while waiting.
func derive(ctx context.Context, passphrase string, h *header) ([]byte, error) {
	select {
	case kdfSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-kdfSlot }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return deriveKey(passphrase, h), nil
}

// Encode compresses payload with zstd and, when passphrase is not empty,
// encrypts the result. An empty passphrase produces an unencrypted file.
// It returns ErrTooLarge when the payload or the resulting file exceeds the
// limits, so an exported file is always importable.
func Encode(ctx context.Context, payload []byte, passphrase string) ([]byte, error) {
	var salt [saltSize]byte
	var nonce [nonceSize]byte
	if passphrase != "" {
		if _, err := rand.Read(salt[:]); err != nil {
			return nil, fmt.Errorf("backup: random salt: %w", err)
		}
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, fmt.Errorf("backup: random nonce: %w", err)
		}
	}

	return encode(ctx, payload, passphrase, salt, nonce)
}

// encode is Encode with an explicit salt and nonce; tests use it to build the
// golden files deterministically.
func encode(ctx context.Context, payload []byte, passphrase string, salt [saltSize]byte, nonce [nonceSize]byte) ([]byte, error) {
	if len(payload) > MaxPayloadSize {
		return nil, ErrTooLarge
	}
	compressed, err := compress(payload)
	if err != nil {
		return nil, err
	}

	h := &header{}
	if passphrase != "" {
		h.flags = flagEncrypted
		h.kdfID = kdfArgon2id
		h.t, h.m, h.p = writeTime, writeMemoryKiB, writeParallelism
		h.salt, h.nonce = salt, nonce
	}
	head := h.marshal()

	// Refuse an oversize file before the expensive key derivation: the
	// output is the header, the compressed stream and, when encrypted, the
	// AEAD tag.
	size := len(head) + len(compressed)
	if passphrase != "" {
		size += chacha20poly1305.Overhead
	}
	if size > MaxFileSize {
		return nil, ErrTooLarge
	}

	var out []byte
	if passphrase == "" {
		out = slices.Concat(head, compressed)
	} else {
		key, err := derive(ctx, passphrase, h)
		if err != nil {
			return nil, err
		}
		aead, err := chacha20poly1305.NewX(key)
		clear(key)
		if err != nil {
			return nil, fmt.Errorf("backup: cipher: %w", err)
		}
		out = aead.Seal(head, h.nonce[:], compressed, head)
	}

	return out, nil
}

// Decode validates and decodes a backup file. It reports whether the file was
// encrypted. A passphrase given for an unencrypted file is ignored.
func Decode(ctx context.Context, file []byte, passphrase string) (payload []byte, encrypted bool, err error) {
	if len(file) > MaxFileSize {
		return nil, false, ErrTooLarge
	}
	h, err := parseHeader(file)
	if err != nil {
		return nil, false, err
	}
	body := file[headerSize:]

	if !h.encrypted() {
		payload, err = decompress(body)

		return payload, false, err
	}
	if passphrase == "" {
		return nil, true, ErrPassphraseRequired
	}
	if len(body) < chacha20poly1305.Overhead {
		// Too short to hold even the tag: same answer as any failed
		// authentication, and no key is derived for it.
		return nil, true, ErrWrongPassphrase
	}
	key, err := derive(ctx, passphrase, h)
	if err != nil {
		return nil, true, err
	}
	aead, err := chacha20poly1305.NewX(key)
	clear(key)
	if err != nil {
		return nil, true, fmt.Errorf("backup: cipher: %w", err)
	}
	compressed, err := aead.Open(nil, h.nonce[:], body, h.rawAAD)
	if err != nil {
		return nil, true, ErrWrongPassphrase
	}
	payload, err = decompress(compressed)

	return payload, true, err
}

func compress(payload []byte) ([]byte, error) {
	enc, err := zstd.NewWriter(nil,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(19)),
		zstd.WithEncoderCRC(true),
		zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(MaxPayloadSize),
	)
	if err != nil {
		return nil, fmt.Errorf("backup: zstd encoder: %w", err)
	}
	defer func() { _ = enc.Close() }()

	return enc.EncodeAll(payload, nil), nil
}

// decompress inflates a zstd stream with bounded memory: the decoder memory
// and window limits reject oversize frames up front and the read limit stops
// a stream that lies about its size.
func decompress(data []byte) ([]byte, error) {
	if len(data) == 0 {
		// An empty stream is a valid zstd "no frames" input, but a backup
		// always holds at least one frame: this is a truncated file.
		return nil, ErrCorrupt
	}
	dec, err := zstd.NewReader(bytes.NewReader(data),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxMemory(MaxPayloadSize),
		zstd.WithDecoderMaxWindow(MaxPayloadSize),
	)
	if err != nil {
		return nil, fmt.Errorf("backup: zstd decoder: %w", err)
	}
	defer dec.Close()
	out, err := io.ReadAll(io.LimitReader(dec, MaxPayloadSize+1))
	if len(out) > MaxPayloadSize || errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) {
		return nil, ErrTooLarge
	}
	if err != nil {
		return nil, ErrCorrupt
	}
	if len(out) == 0 {
		// A backup always carries a payload: an empty one is a damaged or
		// foreign file, not a configuration.
		return nil, ErrCorrupt
	}

	return out, nil
}
