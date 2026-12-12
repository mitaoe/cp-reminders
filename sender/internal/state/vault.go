package state

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"filippo.io/age"
)

const (
	postQuantumIdentityPrefix = "AGE-SECRET-KEY-PQ-1"
	classicIdentityPrefix     = "AGE-SECRET-KEY-1"
)

var errInvalidIdentity = errors.New("invalid age identity")

type publicKey interface {
	age.Recipient
	fmt.Stringer
}

type Vault struct {
	id        age.Identity
	recipient publicKey
}

func GenerateIdentity() (identity, recipient string, err error) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		return "", "", fmt.Errorf("generate identity: %w", err)
	}
	return id.String(), id.Recipient().String(), nil
}

func NewVault(identity string) (*Vault, error) {
	identity = strings.TrimSpace(identity)
	switch {
	case strings.HasPrefix(identity, postQuantumIdentityPrefix):
		id, err := age.ParseHybridIdentity(identity)
		if err != nil {
			return nil, errInvalidIdentity
		}
		return &Vault{id: id, recipient: id.Recipient()}, nil
	case strings.HasPrefix(identity, classicIdentityPrefix):
		id, err := age.ParseX25519Identity(identity)
		if err != nil {
			return nil, errInvalidIdentity
		}
		return &Vault{id: id, recipient: id.Recipient()}, nil
	}
	return nil, errInvalidIdentity
}

func (v *Vault) Recipient() string {
	return v.recipient.String()
}

func (v *Vault) Seal(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("seal: %w", err)
	}
	defer in.Close()
	err = writeAtomic(dst, func(w io.Writer) error {
		enc, err := age.Encrypt(w, v.recipient)
		if err != nil {
			return err
		}
		if _, err := io.Copy(enc, in); err != nil {
			return err
		}
		return enc.Close()
	})
	if err != nil {
		return fmt.Errorf("seal %s: %w", dst, err)
	}
	return nil
}

func (v *Vault) Unseal(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("unseal: %w", err)
	}
	defer in.Close()
	err = writeAtomic(dst, func(w io.Writer) error {
		dec, err := age.Decrypt(in, v.id)
		if err != nil {
			return err
		}
		_, err = io.Copy(w, dec)
		return err
	})
	if err != nil {
		return fmt.Errorf("unseal %s: %w", src, err)
	}
	return nil
}
