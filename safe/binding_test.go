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

package safe

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const testSecret = "1234567890123456"

func TestVersionDetectsV1AndV2(t *testing.T) {
	v1 := NewEncryptedString("secret", testSecret)
	require.Equal(t, VersionV1, v1.Version())
	require.True(t, strings.HasPrefix(v1.String(), ciphertextPrefix+"$"))
	require.False(t, strings.HasPrefix(v1.String(), ciphertextPrefix+"$v2$"))

	v2 := NewEncryptedString("secret", testSecret, WithBinding("api.example.com"))
	require.Equal(t, VersionV2, v2.Version())
	require.True(t, strings.HasPrefix(v2.String(), ciphertextPrefix+"$v2$"))

	require.Equal(t, VersionNone, (&String{}).Version())
	require.Equal(t, VersionNone, (&String{value: "plaintext"}).Version())
}

func TestWithBindingRoundTrip(t *testing.T) {
	enc := NewEncryptedString("sk-live", testSecret, WithBinding("api.example.com"))
	require.Equal(t, VersionV2, enc.Version())

	got, err := enc.UnsafeString()
	require.NoError(t, err)
	require.Equal(t, "sk-live", got)

	wrong := NewEncryptedString(enc.String(), testSecret, WithBinding("evil.example"))
	_, err = wrong.UnsafeString()
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrBindingMismatch))

	missing := NewEncryptedString(enc.String(), testSecret)
	_, err = missing.UnsafeString()
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrBindingRequired))
}

func TestWithBindingOnLegacyCiphertext(t *testing.T) {
	legacy := NewEncryptedString("sk-live", testSecret)
	require.Equal(t, VersionV1, legacy.Version())

	wrapped := NewEncryptedString(legacy.String(), testSecret, WithBinding("api.example.com"))
	require.Equal(t, VersionV1, wrapped.Version())
	_, err := wrapped.UnsafeString()
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrLegacyCiphertext))

	// No binding: legacy ciphertext keeps working.
	plain, err := NewEncryptedString(legacy.String(), testSecret).UnsafeString()
	require.NoError(t, err)
	require.Equal(t, "sk-live", plain)
}

func TestEncryptDecryptWithBinding(t *testing.T) {
	ct, err := Encrypt([]byte("payload"), testSecret, NewEncryptOptions(WithFixAlgo, WithBinding("smtp.example.com")))
	require.NoError(t, err)
	require.Equal(t, VersionV2, CipherVersion(ct))

	got, err := Decrypt(ct, testSecret, WithBinding("smtp.example.com"))
	require.NoError(t, err)
	require.Equal(t, "payload", string(got))

	_, err = Decrypt(ct, testSecret)
	require.ErrorIs(t, err, ErrBindingRequired)

	_, err = Decrypt(ct, testSecret, WithBinding("other.example.com"))
	require.ErrorIs(t, err, ErrBindingMismatch)

	v1, err := Encrypt([]byte("payload"), testSecret, NewEncryptOptions(WithFixAlgo))
	require.NoError(t, err)
	_, err = Decrypt(v1, testSecret, WithBinding("smtp.example.com"))
	require.ErrorIs(t, err, ErrLegacyCiphertext)
}

func TestSetBindingForScannedValue(t *testing.T) {
	stored := NewEncryptedString("ldap-pass", testSecret, WithBinding("ldap.example.com")).String()
	var scanned String
	require.NoError(t, scanned.Scan(stored))
	require.Equal(t, VersionV2, scanned.Version())

	scanned.SetSecret(testSecret)
	_, err := scanned.UnsafeString()
	require.ErrorIs(t, err, ErrBindingRequired)

	scanned.SetBinding("ldap.example.com")
	got, err := scanned.UnsafeString()
	require.NoError(t, err)
	require.Equal(t, "ldap-pass", got)
}

func TestWithBindingRejectsEmptySecret(t *testing.T) {
	enc := NewEncryptedString("sk-live", "", WithBinding("api.example.com"))
	require.NotEqual(t, "sk-live", enc.String())
	_, err := enc.UnsafeString()
	require.Error(t, err)
}

func TestDecryptShortCiphertextNoPanic(t *testing.T) {
	require.NotPanics(t, func() {
		_, err := Decrypt("{CRYPT}$2$YQAA", testSecret)
		require.Error(t, err)
	})
	require.NotPanics(t, func() {
		_, err := Decrypt("{CRYPT}$0$AAAA$", testSecret)
		require.Error(t, err)
	})
}

func TestUpdateSecretPreservesBinding(t *testing.T) {
	enc := NewEncryptedString("sk-live", testSecret, WithBinding("api.example.com"))
	enc.UpdateSecret("abcdefghijklmnop")
	require.Equal(t, VersionV2, enc.Version())
	got, err := enc.UnsafeString()
	require.NoError(t, err)
	require.Equal(t, "sk-live", got)

	_, err = NewEncryptedString(enc.String(), "abcdefghijklmnop", WithBinding("evil.example")).UnsafeString()
	require.ErrorIs(t, err, ErrBindingMismatch)
}
