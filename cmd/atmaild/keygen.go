package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/shindakun/atmail.network/internal/auth"
)

// keygen writes a new session key file and, when asked, an OAuth client key
// file. It refuses to replace a file.
func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	keyFile := fs.String("key-file", "", "session key file to create (serve -key-file)")
	clientKey := fs.String("client-key", "", "OAuth client key file to create (serve -client-key)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *keyFile == "" && *clientKey == "" {
		return errors.New("keygen needs -key-file, -client-key, or both")
	}
	if *keyFile != "" {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		if err := writeNew(*keyFile, hex.EncodeToString(key)+"\n"); err != nil {
			return err
		}
		fmt.Println("wrote", *keyFile)
	}
	if *clientKey != "" {
		k, err := auth.NewClientKey()
		if err != nil {
			return err
		}
		if err := writeNew(*clientKey, k+"\n"); err != nil {
			return err
		}
		fmt.Println("wrote", *clientKey)
	}
	return nil
}

func writeNew(path, body string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(body); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
