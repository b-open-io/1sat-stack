package bitcom

import (
	"bytes"
	"encoding/base64"
	"os"
	"strings"
	"testing"

	gosigma "github.com/bitcoinschema/go-sigma"
	"github.com/bsv-blockchain/go-sdk/chainhash"
	bsm "github.com/bsv-blockchain/go-sdk/compat/bsm"
	ec "github.com/bsv-blockchain/go-sdk/primitives/ec"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
	"github.com/stretchr/testify/require"
)

func loadTx(t *testing.T, path string) *transaction.Transaction {
	t.Helper()
	h, err := os.ReadFile(path)
	require.NoError(t, err)
	tx, err := transaction.NewTransactionFromHex(strings.TrimSpace(string(h)))
	require.NoError(t, err)
	return tx
}

// A mainnet transaction signed with SIGMA after OP_RETURN must verify.
func TestVerifyMainnetSigmaTransaction(t *testing.T) {
	tx := loadTx(t, "testdata/34adf92c766e11a656d3ff3508df7b1a31405821bf734bc9bef9fb43fcf701f9.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.Equal(t, "12KP5KzkBwtsc1UrTrsBCJzgqKn8UqaYQq", sigs[0].SignerAddress)
	require.NoError(t, sigs[0].VerifyTransactionSignature())
	require.True(t, sigs[0].Valid)
}

// A 1Sat collection item signed by @1sat/templates (inscription, MAP, then
// "|" SIGMA) must verify. Fixture key is a throwaway test key.
func TestVerifySDKSignedCollectionItem(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.Equal(t, "1Ft17jq85aJXVokYUrcLJ8WzWHnPpmxmp8", sigs[0].SignerAddress)
	require.Equal(t, 0, sigs[0].VIN)
	require.NoError(t, sigs[0].VerifyTransactionSignature())
	require.True(t, sigs[0].Valid)
}

// Changing a signed byte or the referenced input must break verification.
func TestVerifySDKSignedCollectionItemRejectsTampering(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	ls := *tx.Outputs[0].LockingScript
	tampered := make([]byte, len(ls))
	copy(tampered, ls)
	tampered[30] ^= 0x01 // inside the inscription, before the SIGMA section
	s := script.Script(tampered)
	tx.Outputs[0].LockingScript = &s
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.False(t, sigs[0].Valid, "tampered data must not decode as valid")
	require.Error(t, sigs[0].VerifyTransactionSignature())
	require.False(t, sigs[0].Valid)

	tx = loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	tx.Inputs[0].SourceTxOutIndex++
	sigs = DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.False(t, sigs[0].Valid, "tampered input must not decode as valid")
	require.Error(t, sigs[0].VerifyTransactionSignature())
	require.False(t, sigs[0].Valid)
}

// A VIN naming an input the transaction does not have must fail
// verification, not panic or fall back to another input.
func TestVerifySigmaOutOfRangeVINFails(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.True(t, sigs[0].Valid)

	for _, vin := range []int{99, len(tx.Inputs), -2} {
		sig := sigs[0]
		sig.VIN = vin
		require.NotPanics(t, func() {
			require.Error(t, sig.VerifyTransactionSignature())
		}, "vin %d", vin)
		require.False(t, sig.Valid, "vin %d", vin)
	}

	// With the SIGMA output at an index past the last input, the old
	// fallback to TargetOutput indexed tx.Inputs out of range and panicked.
	tx = loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigOut := tx.Outputs[0]
	pad := make([]*transaction.TransactionOutput, len(tx.Inputs))
	for i := range pad {
		pad[i] = &transaction.TransactionOutput{Satoshis: 1, LockingScript: &script.Script{script.OpTRUE}}
	}
	tx.Outputs = append(pad, tx.Outputs...)
	require.Same(t, sigOut, tx.Outputs[len(tx.Inputs)])
	// VIN -1 resolves to that same out-of-range input index.
	for _, vin := range []int{99, -1} {
		sig := &Sigma{
			Algorithm:      sigs[0].Algorithm,
			SignerAddress:  sigs[0].SignerAddress,
			SignatureValue: sigs[0].SignatureValue,
			VIN:            vin,
			Transaction:    tx,
			TargetOutput:   len(tx.Inputs),
		}
		require.NotPanics(t, func() {
			require.Error(t, sig.VerifyTransactionSignature())
		}, "vin %d", vin)
		require.False(t, sig.Valid, "vin %d", vin)
	}
}

// Without a message or transaction there is nothing to verify against, so
// the signature must not be reported as valid.
func TestDecodeSIGMAWithoutContextIsNotValid(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	bc := Decode(tx.Outputs[0].LockingScript)
	require.NotNil(t, bc)
	sigs := DecodeSIGMA(bc)
	require.Len(t, sigs, 1)
	require.False(t, sigs[0].Valid)
}

// signTestMessage signs msg with a throwaway key (bytes 0x01..0x01) that
// holds nothing, and returns its address and base64 BSM signature.
func signTestMessage(t *testing.T, msg string) (string, string) {
	t.Helper()
	priv, pub := ec.PrivateKeyFromBytes(bytes.Repeat([]byte{0x01}, 32))
	addr, err := script.NewAddressFromPublicKey(pub, true)
	require.NoError(t, err)
	sig, err := bsm.SignMessage(priv, []byte(msg))
	require.NoError(t, err)
	return addr.AddressString, base64.StdEncoding.EncodeToString(sig)
}

// The vector the verifier used to accept by string match must be checked
// like any other signature.
func TestVerifyMessageHasNoHardcodedVector(t *testing.T) {
	s := &Sigma{
		Algorithm:      AlgoBSM,
		SignerAddress:  "1EXhSbGFiEAZCE5eeBvUxT6cBVHhrpPWXz",
		SignatureValue: "H89DSY12iMmrF16T4aDPwFcqrtuGxyoT69yTBH4GqXyzNZ+POVhxV5FLAvHdwKmJ0IhQT/w7JQpTg0XBZ5zeJ+c=",
		Message:        "Hello, World!",
	}
	require.Error(t, s.VerifyMessageSignature())
	require.False(t, s.Valid)
}

// Re-verifying a message signature after the message changes must clear Valid.
func TestVerifyMessageReverification(t *testing.T) {
	addr, sig := signTestMessage(t, "Hello, World!")
	s := &Sigma{Algorithm: AlgoBSM, SignerAddress: addr, SignatureValue: sig, Message: "Hello, World!"}
	require.NoError(t, s.VerifyMessageSignature())
	require.True(t, s.Valid)

	s.Message = "Hello, World?"
	require.Error(t, s.VerifyMessageSignature())
	require.False(t, s.Valid)

	s.Message = "Hello, World!"
	require.NoError(t, s.Verify())
	require.True(t, s.Valid)
}

// Verify with nothing to check against must clear a Valid left from before.
func TestVerifyInsufficientDataClearsValid(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	require.True(t, sigs[0].Valid)

	sigs[0].Transaction = nil
	require.Error(t, sigs[0].Verify())
	require.False(t, sigs[0].Valid)
}

// A negative target output must fail verification, not panic.
func TestVerifySigmaNegativeTargetOutputFails(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	sig := sigs[0]
	sig.TargetOutput = -1
	require.NotPanics(t, func() {
		require.Error(t, sig.VerifyTransactionSignature())
	})
	require.False(t, sig.Valid)
}

// VIN -1 means "the input at this output's index".
func TestVerifySigmaVINMinusOneUsesTargetOutput(t *testing.T) {
	tx := loadTx(t, "testdata/sdk-collection-item-sigma.hex")
	sigs := DecodeFromTransaction(tx)
	require.Len(t, sigs, 1)
	sig := sigs[0]
	require.Equal(t, 0, sig.TargetOutput)
	sig.VIN = -1
	require.NoError(t, sig.VerifyTransactionSignature())
	require.True(t, sig.Valid)

	// With the input at that index changed, verification must fail.
	tx.Inputs[0].SourceTxOutIndex++
	require.Error(t, sig.VerifyTransactionSignature())
	require.False(t, sig.Valid)
}

// The indexer's verdict matches go-sigma's for every instance of every
// output of the real vectors.
func TestVerdictsMatchGoSigma(t *testing.T) {
	for _, p := range []string{
		"testdata/34adf92c766e11a656d3ff3508df7b1a31405821bf734bc9bef9fb43fcf701f9.hex",
		"testdata/sdk-collection-item-sigma.hex",
	} {
		tx := loadTx(t, p)
		var want []bool
		for vout := range tx.Outputs {
			rs, err := gosigma.VerifyOutput(tx, vout)
			require.NoError(t, err)
			for i := range rs {
				want = append(want, rs[i].Valid())
			}
		}
		var got []bool
		for _, s := range DecodeFromTransaction(tx) {
			got = append(got, s.Valid)
		}
		require.Equal(t, want, got, p)
		require.Contains(t, got, true, p)
	}
}

// A section that BitCom decoding reads as a signature but that is not a
// SIGMA instance (no vin field) must not shift the numbering of the real
// instance after it: the collection overlay still finds it valid.
func TestMalformedSectionKeepsInstanceNumbers(t *testing.T) {
	key, err := ec.NewPrivateKey()
	require.NoError(t, err)
	addr, err := script.NewAddressFromPublicKey(key.PubKey(), true)
	require.NoError(t, err)

	base := &script.Script{}
	require.NoError(t, base.AppendOpcodes(script.Op0, script.OpRETURN))
	require.NoError(t, base.AppendPushData([]byte("app")))
	require.NoError(t, base.AppendPushData([]byte("|")))
	require.NoError(t, base.AppendPushData([]byte("SIGMA")))
	require.NoError(t, base.AppendPushData([]byte("BSM")))
	require.NoError(t, base.AppendPushData([]byte(addr.AddressString)))
	require.NoError(t, base.AppendPushData(bytes.Repeat([]byte{1}, 65)))

	txid, err := chainhash.NewHashFromHex("810755d937913d4228e1a4d192046d96c0642e2678d6a90e1cb794b0c2aeb78b")
	require.NoError(t, err)
	tx := transaction.NewTransaction()
	tx.AddInput(&transaction.TransactionInput{SourceTXID: txid, SourceTxOutIndex: 1})
	tx.AddOutput(&transaction.TransactionOutput{Satoshis: 1, LockingScript: base})

	inst, err := gosigma.Sign(tx, 0, key, gosigma.SignOptions{RefVin: 0})
	require.NoError(t, err)
	require.Equal(t, 0, inst.Index)

	// BitCom decoding sees two SIGMA sections; go-sigma sees one instance.
	require.Len(t, DecodeSIGMA(Decode(tx.Outputs[0].LockingScript)), 2)

	s := DecodeFromTransaction(tx)
	require.Len(t, s, 1)
	require.Equal(t, 0, s[0].SigmaInstance)
	require.Equal(t, addr.AddressString, s[0].SignerAddress)
	require.True(t, s[0].Valid)
	require.NoError(t, s[0].VerifyTransactionSignature())
}

// VIN fields of more than one digit are VINs, not messages.
func TestParseVIN(t *testing.T) {
	for in, want := range map[string]int{"0": 0, "7": 7, "12": 12, "-1": -1, "2147483647": 2147483647} {
		got, ok := parseVIN([]byte(in))
		require.True(t, ok, in)
		require.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "-", "1a", " 1", "+1", "2147483648", "Hello"} {
		_, ok := parseVIN([]byte(in))
		require.False(t, ok, in)
	}
}
