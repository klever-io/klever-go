package main

import (
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	utils "github.com/klever-io/klever-go/cmd/operator/utils"
	"github.com/klever-io/klever-go/crypto/pubkeyConverter"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/tools"
	"github.com/spf13/cobra"
)

const mldsa44Type = "mldsa44"

const defaultMLDSA44KeyFile = "./mldsa44Key.pem"

var (
	mldsa44KeyFilenameTemplate = "mldsa44Key%s.pem"

	keyIDConverter, _ = pubkeyConverter.NewHexPubkeyConverter(keyid.Size)
)

// mldsa44Key is an ML-DSA-44 permission key. Its PEM holds the 32-byte seed, labelled with the key id.
type mldsa44Key struct {
	private *mldsa.PrivateKey
	id      []byte
}

func newMLDSA44Key(private *mldsa.PrivateKey) (mldsa44Key, error) {
	id, err := keyid.KeyID(keyid.MLDSA44, private.PublicKey().Bytes())
	if err != nil {
		return mldsa44Key{}, err
	}

	return mldsa44Key{private: private, id: id}, nil
}

func generateMLDSA44Keys(numKeys int) ([]mldsa44Key, error) {
	if numKeys < 1 {
		return nil, fmt.Errorf("number of keys should be a number greater or equal to 1")
	}

	keys := make([]mldsa44Key, 0, numKeys)
	for i := 0; i < numKeys; i++ {
		private, err := mldsa.GenerateKey(mldsa.MLDSA44())
		if err != nil {
			return nil, err
		}
		k, err := newMLDSA44Key(private)
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}

	return keys, nil
}

// outputMLDSA44Keys writes the keys as wallet keys are, then prints what is public of each to out
func outputMLDSA44Keys(out io.Writer, keys []mldsa44Key, consoleOut bool, noSplit bool, password string) error {
	pemKeys := make([]key, 0, len(keys))
	for _, k := range keys {
		pemKeys = append(pemKeys, key{skBytes: k.private.Bytes(), pkBytes: k.id})
	}

	var err error
	if consoleOut {
		err = printSliceKeys("ML-DSA-44 keys:", pemKeys, keyIDConverter, password)
	} else {
		err = saveSliceKeys(mldsa44KeyFilenameTemplate, pemKeys, keyIDConverter, noSplit, password)
	}
	if err != nil {
		return err
	}

	for _, k := range keys {
		_, err = fmt.Fprintf(out, "Key id: %x\nPublic key: %x\n", k.id, k.private.PublicKey().Bytes())
		if err != nil {
			return err
		}
	}

	return nil
}

func newMLDSAProofCmd() *cobra.Command {
	var (
		keyFile string
		keyIdx  int
	)

	cmd := &cobra.Command{
		Use:   "mldsa-proof",
		Short: "prove possession of an ML-DSA-44 permission key",
		Long: `Signs, with the ML-DSA-44 key of a mldsa44Key.pem, the proof of possession an account permission
update requires when it adds the key.

The private key is read locally and never printed. The key id, the public key and the proof are
the keyId, publicKey and proof of the signer in the update. They name no account, so a co-signer
can hand them over once, for any account.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			password, err := utils.GetPassphrase(pwd, pwdFilePath)
			if err != nil {
				return err
			}

			k, err := loadMLDSA44Key(keyFile, keyIdx, password)
			if err != nil {
				return err
			}
			proof, err := k.proof()
			if err != nil {
				return err
			}

			_, err = fmt.Fprintf(os.Stdout, "Key id: %x\nPublic key: %x\nProof: %x\n", k.id, k.private.PublicKey().Bytes(), proof)
			return err
		},
	}

	cmd.Flags().StringVar(&keyFile, "key-file", defaultMLDSA44KeyFile, "ML-DSA-44 key pem file --key-file=./mldsa44Key.pem")
	cmd.Flags().IntVar(&keyIdx, "key-index", 0, "0-based index of the key to use from the pem file")
	cmd.Flags().StringVarP(&pwd, "password", "p", "", "Password of the pem file; -p alone prompts for it, so it stays out of the shell history")
	cmd.Flags().Lookup("password").NoOptDefVal = "*"

	return cmd
}

// loadMLDSA44Key loads the key at index of pemFile and checks it is the one the file names
func loadMLDSA44Key(pemFile string, index int, password string) (mldsa44Key, error) {
	encodedSeed, label, err := tools.LoadSkPkFromPemFile(pemFile, index, password)
	if err != nil {
		return mldsa44Key{}, fmt.Errorf("loading ML-DSA-44 key: %w", err)
	}

	labelID, err := keyIDConverter.Decode(label)
	if err != nil {
		return mldsa44Key{}, fmt.Errorf("%s is not an ML-DSA-44 key file: it names %s, not a key id", pemFile, label)
	}

	// the errors below do not wrap the cause: the decoder echoes its input, which is the private key
	seed, err := hex.DecodeString(string(encodedSeed))
	if err != nil {
		return mldsa44Key{}, fmt.Errorf("%s holds a secret key that is not hex", pemFile)
	}
	if len(seed) != mldsa.PrivateKeySize {
		return mldsa44Key{}, fmt.Errorf("%s holds a secret key of %d bytes, want a %d-byte seed", pemFile, len(seed), mldsa.PrivateKeySize)
	}
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	if err != nil {
		return mldsa44Key{}, err
	}

	k, err := newMLDSA44Key(private)
	if err != nil {
		return mldsa44Key{}, err
	}
	if !bytes.Equal(labelID, k.id) {
		return mldsa44Key{}, fmt.Errorf("key id in %s does not match its private key", pemFile)
	}

	return k, nil
}

// proof signs the key's possession message under the proof context, never the transaction one, so
// it can't pass as a transaction signature
func (k mldsa44Key) proof() ([]byte, error) {
	message, err := keyid.PossessionMessage(k.id)
	if err != nil {
		return nil, err
	}

	return k.private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.ProofContext})
}
