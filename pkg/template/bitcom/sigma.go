// Package sigma provides functionality for creating and verifying Sigma signatures
// for Bitcoin SV transactions. Sigma is a digital signature scheme for signing
// Bitcoin transaction data.
package bitcom

import (
	"encoding/base64"
	"fmt"
	"strconv"

	gosigma "github.com/bitcoinschema/go-sigma"
	"github.com/bsv-blockchain/go-sdk/script"
	"github.com/bsv-blockchain/go-sdk/transaction"
)

// SIGMAPrefix is another recognized prefix in some implementations
const SIGMAPrefix = "SIGMA"

// SignatureAlgorithm represents the algorithm used for the signature
type SignatureAlgorithm string

const (
	// AlgoECDSA represents the ECDSA signature algorithm
	AlgoECDSA SignatureAlgorithm = "ECDSA"

	// AlgoSHA256ECDSA represents SHA256+ECDSA signature algorithm
	AlgoSHA256ECDSA SignatureAlgorithm = "SHA256-ECDSA"

	// AlgoBSM represents Bitcoin Signed Message algorithm
	AlgoBSM SignatureAlgorithm = "BSM"
)

// Sigma represents a Sigma signature
type Sigma struct {
	Algorithm      SignatureAlgorithm `json:"algorithm"`
	SignerAddress  string             `json:"signerAddress"`
	SignatureValue string             `json:"signatureValue"`
	Message        string             `json:"message,omitempty"`
	Nonce          string             `json:"nonce,omitempty"`
	VIN            int                `json:"vin,omitempty"`
	Valid          bool               `json:"valid,omitempty"`

	// Transaction information (optional, only for tx-based signatures)
	Transaction   *transaction.Transaction `json:"-"`
	TargetOutput  int                      `json:"-"`
	TargetInput   int                      `json:"-"`
	SigmaInstance int                      `json:"-"`
}

// DecodeSIGMA decodes the Sigma data from the bitcom protocols
func DecodeSIGMA(b *Bitcom) []*Sigma {
	signatures := []*Sigma{}

	// Safety check for nil
	if b == nil || len(b.Protocols) == 0 {
		return signatures
	}

	for _, proto := range b.Protocols {
		// Check for SIGMA prefix
		if proto.Protocol == SIGMAPrefix {
			pos := 0 // Start from beginning of script
			scr := script.NewFromBytes(proto.Script)

			sigma := &Sigma{}

			// Read ALGORITHM - handle the case where it's prefixed with length
			if op, err := scr.ReadOp(&pos); err != nil {
				continue
			} else {
				// The algorithm field is prefixed with its length (03) for "BSM"
				if len(op.Data) > 1 && op.Data[0] == 0x03 {
					sigma.Algorithm = SignatureAlgorithm(string(op.Data[1:])) // Skip the length byte
				} else {
					sigma.Algorithm = SignatureAlgorithm(string(op.Data))
				}
			}

			// Read SIGNER ADDRESS - handle the case where it's prefixed with quotes
			if op, err := scr.ReadOp(&pos); err != nil {
				continue
			} else {
				if len(op.Data) > 1 && op.Data[0] == '"' {
					// If it starts with a quote, trim the quotes
					sigma.SignerAddress = string(op.Data[1 : len(op.Data)-1])
				} else {
					sigma.SignerAddress = string(op.Data)
				}
			}

			// Read SIGNATURE VALUE
			if op, err := scr.ReadOp(&pos); err != nil {
				continue
			} else {
				// Base64 encode the signature value
				sigma.SignatureValue = base64.StdEncoding.EncodeToString(op.Data)
			}

			// Try to read optional fields
			if op, err := scr.ReadOp(&pos); err == nil {
				// A decimal number is the VIN field; anything else is a message.
				if vin, ok := parseVIN(op.Data); ok {
					sigma.VIN = vin
				} else {
					// This is probably a message field
					sigma.Message = string(op.Data)

					// Try to read nonce if it exists
					if op, err := scr.ReadOp(&pos); err == nil {
						sigma.Nonce = string(op.Data)
					}
				}
			}

			// Validate the signature if we have the necessary data
			if sigma.SignerAddress != "" && sigma.SignatureValue != "" {
				// For signatures with explicit message field
				if sigma.Message != "" {
					_ = sigma.VerifyMessageSignature()
				} else if sigma.Transaction != nil {
					// For transaction signatures, we need to derive the message from transaction data
					_ = sigma.VerifyTransactionSignature()
				}
				// Without a message or transaction context the signature cannot
				// be verified, so Valid stays false.
			}

			signatures = append(signatures, sigma)
		}
	}
	return signatures
}

// GetSignatureBytes returns the signature as a byte array
func (s *Sigma) GetSignatureBytes() ([]byte, error) {
	if s.SignatureValue == "" {
		return nil, nil
	}

	// Signatures are always base64 encoded
	decoded, err := base64.StdEncoding.DecodeString(s.SignatureValue)
	if err != nil {
		return nil, fmt.Errorf("failed to decode base64 signature: %w", err)
	}

	return decoded, nil
}

// Verify is a generic verification method that chooses the appropriate verification strategy
func (s *Sigma) Verify() error {
	s.Valid = false
	if s.Message != "" {
		return s.VerifyMessageSignature()
	} else if s.Transaction != nil {
		return s.VerifyTransactionSignature()
	}
	return fmt.Errorf("insufficient data for verification")
}

// VerifyMessageSignature validates a Sigma signature against a simple message
func (s *Sigma) VerifyMessageSignature() error {
	s.Valid = false
	// Check if we have the necessary data to verify
	if s.SignerAddress == "" || s.SignatureValue == "" || s.Message == "" {
		return fmt.Errorf("missing required data for message signature verification")
	}
	if err := checkAlgorithm(s.Algorithm); err != nil {
		return err
	}

	sigBytes, err := s.GetSignatureBytes()
	if err != nil {
		return err
	}

	sig := &gosigma.Sig{
		Address:   s.SignerAddress,
		Signature: sigBytes,
		Algorithm: gosigma.Algorithm(s.Algorithm),
	}
	if err := gosigma.VerifyMessage(sig, []byte(s.Message), nil); err != nil {
		return fmt.Errorf("%s verification failed: %w", s.Algorithm, err)
	}
	s.Valid = true
	return nil
}

// VerifyTransactionSignature validates a Sigma signature against transaction
// data with go-sigma: message = sha256(inputHash || dataHash), where
// inputHash covers the outpoint of input VIN (-1 means the input with the
// output's index) and dataHash covers the output's script before this
// instance's separator.
func (s *Sigma) VerifyTransactionSignature() error {
	s.Valid = false
	// Check if we have the necessary data to verify
	if s.SignerAddress == "" || s.SignatureValue == "" || s.Transaction == nil {
		return fmt.Errorf("missing required data for transaction signature verification")
	}
	if err := checkAlgorithm(s.Algorithm); err != nil {
		return err
	}

	err := gosigma.VerifyBase64(s.Transaction, s.TargetOutput, s.SigmaInstance, s.VIN,
		gosigma.Algorithm(s.Algorithm), s.SignerAddress, s.SignatureValue)
	if err != nil {
		return fmt.Errorf("%s verification failed for transaction: %w", s.Algorithm, err)
	}
	s.Valid = true
	return nil
}

// checkAlgorithm accepts the algorithms this indexer verifies: BSM, and the
// legacy names ECDSA and SHA256-ECDSA, which are BSM signatures.
func checkAlgorithm(a SignatureAlgorithm) error {
	switch a {
	case AlgoBSM, AlgoECDSA, AlgoSHA256ECDSA:
		return nil
	default:
		return fmt.Errorf("unsupported signature algorithm: %s", a)
	}
}

// parseVIN reads a VIN field: an optionally negative decimal number that
// fits an int32, as SIGMA writers emit it.
func parseVIN(b []byte) (int, bool) {
	if len(b) == 0 || len(b) > 11 {
		return 0, false
	}
	digits := b
	if b[0] == '-' {
		digits = b[1:]
	}
	if len(digits) == 0 {
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(string(b), 10, 32)
	if err != nil {
		return 0, false
	}
	return int(n), true
}

// DecodeFromTransaction decodes and verifies the Sigma signatures in every
// output of a transaction. See [SigmasFromOutput].
func DecodeFromTransaction(tx *transaction.Transaction) []*Sigma {
	if tx == nil {
		return nil
	}
	var all []*Sigma
	for vout := range tx.Outputs {
		all = append(all, SigmasFromOutput(tx, vout)...)
	}
	return all
}

// SigmasFromOutput reads and verifies the SIGMA instances in output vout of
// tx with go-sigma, which walks the script once and numbers instances with
// the same scanner signers use. SigmaInstance is that number, so it always
// names the section whose bytes were checked, even after a malformed
// section. Sections whose fields cannot be read are left out. Valid is set
// only for an algorithm this indexer accepts whose signature verified.
func SigmasFromOutput(tx *transaction.Transaction, vout int) []*Sigma {
	results, err := gosigma.VerifyOutput(tx, vout)
	if err != nil {
		return nil
	}
	var out []*Sigma
	for i := range results {
		r := &results[i]
		if r.Address == "" || len(r.Signature) == 0 {
			continue
		}
		s := &Sigma{
			Algorithm:      SignatureAlgorithm(r.Algorithm),
			SignerAddress:  r.Address,
			SignatureValue: base64.StdEncoding.EncodeToString(r.Signature),
			VIN:            r.Vin,
			Transaction:    tx,
			TargetOutput:   vout,
			SigmaInstance:  r.Index,
		}
		s.Valid = r.Valid() && checkAlgorithm(s.Algorithm) == nil
		out = append(out, s)
	}
	return out
}
