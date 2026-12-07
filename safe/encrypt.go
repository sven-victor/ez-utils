// Copyright 2026 Sven Victor
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package safe provides encryption, hashing, and secret-string helpers.
package safe

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/des"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/tea" //nolint:staticcheck
)

// SecretEnvName is the environment variable that holds the default encryption key.
var SecretEnvName = "GLOBAL_ENCRYPT_KEY"

// Ciphertext version markers returned by Version / CipherVersion.
const (
	VersionNone = ""
	VersionV1   = "v1"
	VersionV2   = "v2"
)

var (
	// ErrLegacyCiphertext is returned when a binding was requested but the
	// ciphertext is the v1 envelope that does not carry a binding.
	ErrLegacyCiphertext = errors.New("legacy ciphertext: binding not present")
	// ErrBindingRequired is returned when decrypting a v2 ciphertext without a binding.
	ErrBindingRequired = errors.New("binding required for this ciphertext")
	// ErrBindingMismatch is returned when the provided binding does not match the envelope.
	ErrBindingMismatch = errors.New("binding mismatch")
	// ErrBindingEncrypt is returned when a binding was requested but encryption could not run.
	ErrBindingEncrypt = errors.New("cannot encrypt with binding")
)

func init() {
	key := os.Getenv(SecretEnvName)
	switch len(key) {
	default:
		fmt.Printf("Crypto: invalid key size %d, please check the environment variable `%s`.\n", len(key), SecretEnvName)
		os.Exit(1)
	case 0, 8, 16, 24, 32:
		break
	}
}

func pkcs5Padding(data []byte, blockSize int) ([]byte, int) {
	padding := blockSize - len(data)%blockSize
	slice1 := []byte{byte(padding)}
	slice2 := bytes.Repeat(slice1, padding)
	return append(data, slice2...), padding
}

// EncryptOptions selects the algorithm, block mode, padding, and optional binding.
type EncryptOptions struct {
	algo    EncryptionAlgorithm
	mode    BlockMode
	padding PaddingMethod
	fixAlgo bool
	binding string
}

// NewEncryptOptions returns EncryptOptions with 3DES, CBC, and PKCS5 defaults, then applies ofs.
func NewEncryptOptions(ofs ...WithOptionsFunc) *EncryptOptions {
	o := EncryptOptions{algo: Algorithm3DES, mode: BlockModeCBC, padding: PKCS5Padding, fixAlgo: false}
	for _, of := range ofs {
		of(&o)
	}
	return &o
}

// WithOptionsFunc mutates EncryptOptions before encryption.
type WithOptionsFunc func(o *EncryptOptions)

// WithAlgorithm returns a WithOptionsFunc that selects algo.
func WithAlgorithm(algo EncryptionAlgorithm) WithOptionsFunc {
	return func(o *EncryptOptions) {
		o.algo = algo
	}
}

// WithMode returns a WithOptionsFunc that selects the block mode.
func WithMode(mode BlockMode) WithOptionsFunc {
	return func(o *EncryptOptions) {
		o.mode = mode
	}
}

// WithPadding returns a WithOptionsFunc that selects the padding method.
func WithPadding(padding PaddingMethod) WithOptionsFunc {
	return func(o *EncryptOptions) {
		o.padding = padding
	}
}

// WithBinding associates ciphertext with an application-defined destination
// (for example a hostname). The binding is stored in the v2 envelope and used
// to derive the encryption key, so the same ciphertext cannot be decrypted for
// a different binding.
func WithBinding(binding string) WithOptionsFunc {
	return func(o *EncryptOptions) {
		o.binding = binding
	}
}

// WithFixAlgo enables adjusting the algorithm to match the key length.
func WithFixAlgo(o *EncryptOptions) {
	o.fixAlgo = true
}

// WithoutFixAlgo disables adjusting the algorithm to match the key length.
func WithoutFixAlgo(o *EncryptOptions) {
	o.fixAlgo = false
}

func fixAlgo(key string, o *EncryptOptions) string {
	switch len(key) {
	case 8:
		if o.algo != AlgorithmDES {
			o.algo = AlgorithmDES
		}
	case 16:
		if o.algo != AlgorithmAES && o.algo != AlgorithmTEA {
			o.algo = AlgorithmAES
		}
	case 24:
		if o.algo != AlgorithmAES && o.algo != Algorithm3DES {
			o.algo = Algorithm3DES
		}
	case 32:
		if o.algo != AlgorithmAES {
			o.algo = AlgorithmAES
		}
	default:
		fixKey := NewHash(sha256.New, []byte(key))
		if o.algo != AlgorithmAES {
			o.algo = AlgorithmAES
		}
		return string(fixKey)
	}
	return key
}

func deriveBoundKey(key, binding string) string {
	sum := sha256.New()
	_, _ = sum.Write([]byte(key))
	_, _ = sum.Write([]byte{0})
	_, _ = sum.Write([]byte(binding))
	return string(sum.Sum(nil))
}

func encodeBinding(binding string) string {
	return base64.StdEncoding.WithPadding(base64.NoPadding).EncodeToString([]byte(binding))
}

func decodeBinding(encoded string) (string, error) {
	raw, err := base64.StdEncoding.WithPadding(base64.NoPadding).DecodeString(encoded)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// CipherVersion reports the envelope version of s without decrypting it.
func CipherVersion(s string) string {
	if !strings.HasPrefix(s, ciphertextPrefix+"$") {
		return VersionNone
	}
	rest := s[len(ciphertextPrefix)+1:]
	if strings.HasPrefix(rest, "v2$") {
		return VersionV2
	}
	if rest == "" {
		return VersionNone
	}
	return VersionV1
}

// Encrypt encrypts originalBytes with key and returns a prefixed ciphertext string.
// When o carries a binding, the result is a v2 envelope bound to that value.
func Encrypt(originalBytes []byte, key string, o *EncryptOptions) (string, error) {
	if o == nil {
		o = NewEncryptOptions(WithFixAlgo)
	}
	if o.binding != "" {
		if key == "" {
			return "", ErrBindingEncrypt
		}
		key = deriveBoundKey(key, o.binding)
		o.algo = AlgorithmAES
		o.fixAlgo = false
	} else if o.fixAlgo {
		key = fixAlgo(key, o)
	}
	block, err := o.algo.NewCipher([]byte(key))
	if err != nil {
		return "", err
	}
	blockSize := block.BlockSize()
	paddingBytes, paddingLength, err := o.padding.Padding(originalBytes, blockSize)
	if err != nil {
		return "", err
	}
	iv := make([]byte, blockSize)
	_, err = rand.Read(iv)
	if err != nil {
		return "", err
	}
	args := []byte{byte(o.mode)<<4 | byte(o.padding), 0, 0, 0, 0}
	binary.BigEndian.PutUint32(args[1:5], uint32(paddingLength))
	if len(iv) >= 5 {
		args[0] = iv[0] ^ args[0]
		args[1] = iv[1] ^ args[1]
		args[2] = iv[2] ^ args[2]
		args[3] = iv[3] ^ args[3]
		args[4] = iv[4] ^ args[4]
	}
	args = append(args, iv...)
	blockMode := o.mode.NewEncrypter(block, iv)
	if blockMode == nil {
		return "", errors.New("unsupported block mode")
	}
	cipherBytes := make([]byte, len(paddingBytes))
	blockMode.CryptBlocks(cipherBytes, paddingBytes)
	argsB64 := base64.StdEncoding.WithPadding(base64.NoPadding).EncodeToString(args)
	cipherB64 := base64.StdEncoding.WithPadding(base64.NoPadding).EncodeToString(cipherBytes)
	if o.binding != "" {
		return fmt.Sprintf("%s$v2$%s$%s$%s$%s",
			ciphertextPrefix,
			o.algo,
			encodeBinding(o.binding),
			argsB64,
			cipherB64,
		), nil
	}
	return fmt.Sprintf("%s$%s$%s$%s", ciphertextPrefix, o.algo, argsB64, cipherB64), nil
}

const ciphertextPrefix = "{CRYPT}"

func applyDecryptOptions(ofs ...WithOptionsFunc) *EncryptOptions {
	if len(ofs) == 0 {
		return &EncryptOptions{}
	}
	return NewEncryptOptions(ofs...)
}

// Decrypt decrypts a string produced by Encrypt and returns the original bytes.
// Optional WithBinding must be supplied for v2 ciphertext and must match the envelope.
func Decrypt(cipherString, key string, ofs ...WithOptionsFunc) (plain []byte, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			plain = nil
			err = fmt.Errorf("invalid ciphertext")
		}
	}()

	o := applyDecryptOptions(ofs...)
	version := CipherVersion(cipherString)
	switch version {
	case VersionNone:
		return nil, errors.New("invalid ciphertext")
	case VersionV1:
		if o.binding != "" {
			return nil, ErrLegacyCiphertext
		}
		return decryptV1(cipherString, key)
	case VersionV2:
		return decryptV2(cipherString, key, o.binding)
	default:
		return nil, errors.New("unsupported ciphertext version")
	}
}

func normalizeKey(key string) string {
	switch len(key) {
	case 8, 16, 24, 32:
		return key
	default:
		return string(NewHash(sha256.New, []byte(key)))
	}
}

func decryptV1(cipherString, key string) ([]byte, error) {
	key = normalizeKey(key)
	if len(cipherString) <= len(ciphertextPrefix)+5 {
		return nil, errors.New("invalid ciphertext")
	}
	if !strings.HasPrefix(cipherString, ciphertextPrefix) ||
		cipherString[len(ciphertextPrefix)] != '$' {
		return nil, errors.New("invalid ciphertext")
	}

	buf := bytes.NewBufferString(cipherString[len(ciphertextPrefix)+1:])
	algo, err := readAlgo(buf)
	if err != nil {
		return nil, err
	}
	block, err := algo.NewCipher([]byte(key))
	if err != nil {
		return nil, err
	}
	return decryptBody(buf, block)
}

func decryptV2(cipherString, key, binding string) ([]byte, error) {
	if binding == "" {
		return nil, ErrBindingRequired
	}
	if !strings.HasPrefix(cipherString, ciphertextPrefix+"$v2$") {
		return nil, errors.New("invalid ciphertext")
	}
	buf := bytes.NewBufferString(cipherString[len(ciphertextPrefix)+len("$v2$"):])
	algo, err := readAlgo(buf)
	if err != nil {
		return nil, err
	}
	bindingField, err := buf.ReadString('$')
	if err != nil {
		return nil, err
	}
	bindingField = strings.TrimSuffix(bindingField, "$")
	envelopeBinding, err := decodeBinding(bindingField)
	if err != nil {
		return nil, errors.New("invalid ciphertext binding")
	}
	if envelopeBinding != binding {
		return nil, ErrBindingMismatch
	}
	derived := deriveBoundKey(key, binding)
	block, err := algo.NewCipher([]byte(derived))
	if err != nil {
		return nil, err
	}
	return decryptBody(buf, block)
}

func readAlgo(buf *bytes.Buffer) (EncryptionAlgorithm, error) {
	algoStr, err := buf.ReadString('$')
	if err != nil {
		return 0, err
	}
	if len(algoStr) < 1 || len(algoStr) > 3 {
		return 0, errors.New("invalid encryption algorithm: " + strings.TrimSuffix(algoStr, "$"))
	}
	algoStr = algoStr[:len(algoStr)-1]
	if len(algoStr) == 1 {
		algoStr = "0" + algoStr
	}
	algos, err := hex.DecodeString(algoStr)
	if err != nil {
		return 0, err
	}
	return EncryptionAlgorithm(algos[0]), nil
}

func decryptBody(buf *bytes.Buffer, block cipher.Block) ([]byte, error) {
	args, err := buf.ReadBytes('$')
	if err != nil {
		return nil, err
	}
	args = bytes.TrimSuffix(args, []byte("$"))
	args, err = base64.StdEncoding.WithPadding(base64.NoPadding).DecodeString(string(args))
	if err != nil {
		return nil, err
	}
	if len(args) < 5 {
		return nil, errors.New("invalid ciphertext")
	}

	iv := args[5:]
	if len(iv) < block.BlockSize() {
		return nil, errors.New("invalid ciphertext")
	}
	if len(iv) >= 5 {
		args[0] = iv[0] ^ args[0]
		args[1] = iv[1] ^ args[1]
		args[2] = iv[2] ^ args[2]
		args[3] = iv[3] ^ args[3]
		args[4] = iv[4] ^ args[4]
	}
	mode := BlockMode(args[0] >> 4)
	padding := PaddingMethod(args[0] & 0x0F)

	s := buf.String()
	cipherBytes, err := base64.StdEncoding.WithPadding(base64.NoPadding).DecodeString(s)
	if err != nil {
		return nil, err
	}
	if len(cipherBytes) == 0 || len(cipherBytes)%block.BlockSize() != 0 {
		return nil, errors.New("invalid ciphertext")
	}
	blockMode := mode.NewDecrypter(block, iv)
	if blockMode == nil {
		return nil, errors.New("unsupported block mode")
	}
	paddingBytes := make([]byte, len(cipherBytes))
	blockMode.CryptBlocks(paddingBytes, cipherBytes)
	paddingLength := int(binary.BigEndian.Uint32(args[1:5]))
	if paddingLength < 0 || paddingLength > len(paddingBytes) {
		return nil, errors.New("invalid ciphertext")
	}
	originalBytes, err := padding.UnPadding(paddingBytes, paddingLength)
	if err != nil {
		return nil, err
	}
	return originalBytes, nil
}

// EncryptionAlgorithm identifies a block cipher used by Encrypt and Decrypt.
type EncryptionAlgorithm byte

// String returns a short hex identifier for the algorithm.
func (algo EncryptionAlgorithm) String() string {
	return strings.ToUpper(strings.TrimPrefix(hex.EncodeToString([]byte{byte(algo)}), "0"))
}

const (
	// Algorithm3DES is Triple DES.
	Algorithm3DES EncryptionAlgorithm = 0
	// AlgorithmDES is DES.
	AlgorithmDES EncryptionAlgorithm = 1
	// AlgorithmAES is AES.
	AlgorithmAES EncryptionAlgorithm = 2
	// AlgorithmTEA is TEA.
	AlgorithmTEA EncryptionAlgorithm = 3
)

// NewCipher returns a cipher.Block for algo using key.
func (algo EncryptionAlgorithm) NewCipher(key []byte) (cipher.Block, error) {
	var err error
	var block cipher.Block
	switch algo {
	case AlgorithmDES:
		block, err = des.NewCipher(key)
	case Algorithm3DES:
		block, err = des.NewTripleDESCipher(key)
	case AlgorithmAES:
		block, err = aes.NewCipher(key)
	case AlgorithmTEA:
		block, err = tea.NewCipher(key)
	default:
		return nil, fmt.Errorf("unknown encryption algorithm 0x%X", algo)
	}
	return block, err
}

// BlockMode identifies a block-cipher mode of operation.
type BlockMode byte

const (
	// BlockModeCBC is Cipher Block Chaining mode.
	BlockModeCBC = 0x00
)

// NewEncrypter returns a cipher.BlockMode that encrypts with b and iv.
func (g BlockMode) NewEncrypter(b cipher.Block, iv []byte) cipher.BlockMode {
	switch g {
	case BlockModeCBC:
		return cipher.NewCBCEncrypter(b, iv)
	}
	return nil
}

// NewDecrypter returns a cipher.BlockMode that decrypts with b and iv.
func (g BlockMode) NewDecrypter(b cipher.Block, iv []byte) cipher.BlockMode {
	switch g {
	case BlockModeCBC:
		return cipher.NewCBCDecrypter(b, iv)
	}
	return nil
}

// PaddingMethod identifies how plaintext is padded to a block-size multiple.
type PaddingMethod byte

const (
	// PKCS5Padding pads data to a multiple of the block size using PKCS#5/PKCS#7.
	PKCS5Padding PaddingMethod = 0x00
)

// Padding appends padding bytes so that data is a multiple of blockSize.
func (p PaddingMethod) Padding(data []byte, blockSize int) ([]byte, int, error) {
	switch p {
	case PKCS5Padding:
		newData, paddingLength := pkcs5Padding(data, blockSize)
		return newData, paddingLength, nil
	default:
		return nil, 0, fmt.Errorf("unknown padding 0x%X", p)
	}
}

// UnPadding removes paddingLength bytes from the end of data.
func (p PaddingMethod) UnPadding(data []byte, paddingLength int) ([]byte, error) {
	switch p {
	case PKCS5Padding:
		if paddingLength < 0 || paddingLength > len(data) {
			return nil, errors.New("invalid padding")
		}
		return data[:(len(data) - int(paddingLength))], nil
	default:
		return nil, fmt.Errorf("unknown padding 0x%X", p)
	}
}
