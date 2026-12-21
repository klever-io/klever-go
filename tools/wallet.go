package tools

import (
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto"
	"github.com/klever-io/klever-go/tools/check"
)

type key struct {
	skBytes []byte
	pkBytes []byte
}

// maxBackupAttempts bounds the search for a backup name that is still free
const maxBackupAttempts = 1000

// renameFile and nowUnix are variables only so that tests can make the backup rename fail and
// put several backups in the same second
var (
	renameFile = os.Rename
	nowUnix    = func() int64 { return time.Now().Unix() }
)

func CreateWallet(walletPemFile string, pwd string, keyGen crypto.KeyGenerator, pubkeyConverter core.PubkeyConverter) ([]byte, string, error) {
	walletKey, err := generateKey(keyGen)
	if err != nil {
		return nil, "", err
	}

	file, err := generateFile(walletPemFile)
	if err != nil {
		return nil, "", err
	}

	addr, err := writeKeyToStream(file, walletKey, pubkeyConverter, pwd)
	if err != nil {
		return nil, "", err
	}

	// flush system buffers to disk
	err = file.Sync()
	if err != nil {
		return nil, "", err
	}

	log.Info("wallet created", "address", addr)

	return []byte(hex.EncodeToString(walletKey.skBytes)), addr, file.Close()
}

func generateKey(keyGen crypto.KeyGenerator) (key, error) {
	sk, pk := keyGen.GeneratePair()
	skBytes, err := sk.ToByteArray()
	if err != nil {
		return key{}, err
	}

	pkBytes, err := pk.ToByteArray()
	if err != nil {
		return key{}, err
	}

	return key{
		skBytes: skBytes,
		pkBytes: pkBytes,
	}, nil
}

func writeKeyToStream(writer io.Writer, key key, pubkeyConverter core.PubkeyConverter, pwd string) (string, error) {
	if check.IfNilReflect(writer) {
		return "", fmt.Errorf("nil writer")
	}

	pkString := pubkeyConverter.Encode(key.pkBytes)

	blk := &pem.Block{
		Type:  "PRIVATE KEY for " + pkString,
		Bytes: []byte(hex.EncodeToString(key.skBytes)),
	}

	if len(pwd) > 0 {
		var err error
		blk, err = EncryptPEMBlock(blk.Type, []byte(hex.EncodeToString(key.skBytes)), pwd)
		if err != nil {
			return "", err
		}
	}

	return pkString, pem.Encode(writer, blk)
}

func generateFile(walletPemFile string) (*os.File, error) {

	dir, file := filepath.Split(walletPemFile)

	if len(dir) == 0 {
		var err error
		dir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}

	err := generateFolder(dir)
	if err != nil {
		return nil, err
	}

	filename := filepath.Join(dir, file)
	filename = filepath.Clean(filename)
	err = BackupFileIfExists(filename, func(suffix string) string {
		return filename + suffix
	})
	if err != nil {
		return nil, err
	}

	err = os.Remove(filename)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	return os.OpenFile(filename, os.O_CREATE|os.O_WRONLY, common.FileModeUserReadWrite)
}

func generateFolder(absPath string) error {
	log.Info("generating files in", "folder", absPath)

	return os.MkdirAll(absPath, common.DefaultDirPermission)
}

// BackupFileIfExists moves filename out of the way to a backup name that no file has yet, so that
// a new file can be written at filename without losing the one that was there. It does nothing
// if filename does not exist.
//
// backupName builds the backup path from a suffix. The suffix is "_<unix seconds>", then
// "_<unix seconds>_1", "_<unix seconds>_2" and so on while the name is taken. An existing backup
// is never replaced. If an error is returned, filename is still in place or is at the backup path
// the error names.
func BackupFileIfExists(filename string, backupName func(suffix string) string) error {
	_, err := os.Stat(filename)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not check %s before backing it up: %w", filename, err)
	}

	timestamp := nowUnix()
	for attempt := 0; attempt < maxBackupAttempts; attempt++ {
		suffix := fmt.Sprintf("_%d", timestamp)
		if attempt > 0 {
			suffix = fmt.Sprintf("%s_%d", suffix, attempt)
		}

		moved, errMove := moveToFreeName(filename, filepath.Clean(backupName(suffix)))
		if moved || errMove != nil {
			return errMove
		}
	}

	return fmt.Errorf("could not back up %s: no free backup name after %d attempts", filename, maxBackupAttempts)
}

// moveToFreeName renames filename to candidate if no file has that name yet. It reports false and
// no error when the name is taken, so that the caller can try the next one.
func moveToFreeName(filename string, candidate string) (bool, error) {
	// os.Rename replaces an existing target, so the name is reserved first: O_EXCL lets a single
	// caller, in this or in any other process, create it, and the rename below then replaces
	// nothing but that empty placeholder
	placeholder, err := os.OpenFile(filepath.Clean(candidate), os.O_CREATE|os.O_EXCL|os.O_WRONLY, common.FileModeUserReadWrite)
	if os.IsExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("could not back up %s: reserving %s: %w", filename, candidate, err)
	}

	// closed before the rename, as Windows does not replace a file that is open
	err = placeholder.Close()
	if err == nil {
		err = renameFile(filename, candidate)
	}
	if err != nil {
		// a rename can report an error after it moved the file (a retried request on a network
		// file system), so the candidate is removed only while it is still the empty placeholder
		info, errStat := os.Lstat(candidate)
		if errStat == nil && info.Mode().IsRegular() && info.Size() == 0 {
			_ = os.Remove(candidate)
		}

		return false, fmt.Errorf("could not back up %s to %s: %w", filename, candidate, err)
	}

	return true, nil
}

func PemFromSK(skBytes []byte, walletPemFile string, pwd string, keyGen crypto.KeyGenerator, pubkeyConverter core.PubkeyConverter) (string, error) {
	sk, err := keyGen.PrivateKeyFromByteArray(skBytes)
	if err != nil {
		return "", err
	}
	pk := sk.GeneratePublic()
	pkBytes, err := pk.ToByteArray()
	if err != nil {
		return "", err
	}

	walletKey := key{
		skBytes: skBytes,
		pkBytes: pkBytes,
	}

	file, err := generateFile(walletPemFile)
	if err != nil {
		return "", err
	}

	addr, err := writeKeyToStream(file, walletKey, pubkeyConverter, pwd)
	if err != nil {
		return "", err
	}

	log.Info("wallet created", "address", addr)

	return addr, file.Close()
}
