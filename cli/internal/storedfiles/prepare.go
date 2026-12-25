// Package storedfiles encrypts pending files for a team's bucket and receives them
// through the same bounded, durable owner as online file transfers.
package storedfiles

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
	receiver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// PartPlainBytes leaves room for AES-GCM's nonce and tag inside the bucket limit.
const PartPlainBytes = teambucket.MaxObjectBytes - 12 - 16

var ErrInvalid = storedmanifest.ErrInvalid

// Prepared holds only ciphertext, in a private temporary directory. Close removes
// it on every sender exit, including an interrupted upload.
type Prepared struct {
	Parts  []wire.Part
	root   string
	sealed *os.File // every part, one after another
	hash   hash.Hash
	size   int64
}

func (p *Prepared) Close() error {
	if p == nil || p.root == "" {
		return nil
	}
	if p.sealed != nil {
		_ = p.sealed.Close() // Windows removes no open file
	}
	err := os.RemoveAll(p.root)
	if err == nil {
		p.root = ""
	}
	return err
}

// Sealed is every part as one file, as a machine keeps them (Pull reads it back through PullConfig.Sealed).
func (p *Prepared) Sealed() filetransfer.Source {
	return filetransfer.Source{Basename: "sealed", Size: p.size, SHA256: [sha256.Size]byte(p.hash.Sum(nil)), Reader: io.NewSectionReader(p.sealed, 0, p.size)}
}

func (p *Prepared) ReadPart(index int) ([]byte, error) {
	if p == nil || p.root == "" || index < 0 || index >= len(p.Parts) {
		return nil, ErrInvalid
	}
	return readPart(p.sealed, p.Parts, index)
}

// readPart reads one part from all of them, one after another.
func readPart(sealed io.ReaderAt, parts []wire.Part, index int) ([]byte, error) {
	var offset int64
	for _, part := range parts[:index] {
		offset += part.Bytes
	}
	data := make([]byte, parts[index].Bytes)
	if _, err := io.ReadFull(io.NewSectionReader(sealed, offset, int64(len(data))), data); err != nil {
		return nil, err
	}
	if digest(data) != parts[index].SHA256 {
		return nil, ErrInvalid
	}
	return data, nil
}

func newCipher(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, ErrInvalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func digest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func partAD(id, manifest string, part wire.Part) []byte {
	data, _ := json.Marshal([]any{"paperboat.files.stored-part", 1, id, manifest, part.Index, part.File, part.Offset})
	return data
}

func validContext(id, manifest string) bool {
	hash, err := hex.DecodeString(manifest)
	return id != "" && len(id) <= 256 && err == nil && len(hash) == 32 && hex.EncodeToString(hash) == manifest
}

// Prepare snapshots the measured sources (manifest is the sealed manifest's digest) as independently authenticated encrypted
// parts. Hashing the bytes again detects a source changed since file selection.
func Prepare(ctx context.Context, id, manifest string, sources []filetransfer.Source, key []byte, directory string) (_ *Prepared, resultErr error) {
	if ctx == nil || !validContext(id, manifest) || !filepath.IsAbs(directory) {
		return nil, ErrInvalid
	}
	if err := filetransfer.ValidateSources(sources, filetransfer.Limits{MaxFileBytes: receiver.AutomaticTransferLimit, MaxBatchFiles: receiver.MaxBatchFiles, MaxBatchBytes: receiver.AutomaticTransferLimit}); err != nil {
		return nil, err
	}
	aead, err := newCipher(key)
	if err != nil {
		return nil, err
	}
	var needed uint64
	for _, source := range sources {
		count := max(int64(1), (source.Size+PartPlainBytes-1)/PartPlainBytes)
		needed += uint64(source.Size + count*int64(aead.NonceSize()+aead.Overhead()))
	}
	free, err := diskspace.Available(directory)
	if err != nil {
		return nil, fmt.Errorf("measure space for encrypted files: %w", err)
	}
	if needed > free {
		return nil, fmt.Errorf("encrypted files need %d bytes; %d bytes are free", needed, free)
	}
	root, err := os.MkdirTemp(directory, "paperboat-stored-")
	if err != nil {
		return nil, err
	}
	p := &Prepared{root: root, hash: sha256.New()}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, p.Close())
		}
	}()
	if p.sealed, err = os.OpenFile(filepath.Join(root, "sealed"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600); err != nil {
		return nil, err
	}
	for index, source := range sources {
		if err := p.prepareFile(ctx, aead, id, manifest, index, source); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func (p *Prepared) prepareFile(ctx context.Context, aead cipher.AEAD, id, manifest string, fileIndex int, source filetransfer.Source) error {
	if _, err := source.Reader.Seek(0, io.SeekStart); err != nil {
		return err
	}
	hash := sha256.New()
	for offset := int64(0); offset < source.Size || offset == 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		size := min(int64(PartPlainBytes), source.Size-offset)
		plain := make([]byte, int(size))
		if _, err := io.ReadFull(source.Reader, plain); err != nil {
			clear(plain)
			return fmt.Errorf("read stored file: %w", err)
		}
		_, _ = hash.Write(plain)
		part := wire.Part{Index: len(p.Parts), File: fileIndex, Offset: offset}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			clear(plain)
			return err
		}
		data := aead.Seal(nonce, nonce, plain, partAD(id, manifest, part))
		clear(plain)
		part.Bytes, part.SHA256 = int64(len(data)), digest(data)
		if _, err := io.MultiWriter(p.sealed, p.hash).Write(data); err != nil {
			return err
		}
		p.size += part.Bytes
		p.Parts = append(p.Parts, part)
		offset += size
		if source.Size == 0 {
			break
		}
	}
	var extra [1]byte
	n, err := source.Reader.Read(extra[:])
	if n != 0 || err != io.EOF || hex.EncodeToString(hash.Sum(nil)) != hex.EncodeToString(source.SHA256[:]) {
		return errors.New("the source changed while preparing stored files; select it again")
	}
	return nil
}
