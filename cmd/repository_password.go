package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"josvisser.nl/erwtensoep/internal/storage"
)

var passwordFile, sourcePasswordFile string

func addEncryptionFlags(cmd *cobra.Command, source bool) {
	cmd.Flags().BoolVar(&options.Encrypt, "encrypt", false, "Require an encrypted destination, creating it only in an empty repository")
	if source {
		cmd.Flags().StringVar(&sourcePasswordFile, "source-password-file", "", "Password file for an encrypted source (defaults to --password-file)")
	}
}

func repositoryPassword(cmd *cobra.Command, source bool) storage.Password {
	return func(create bool) ([]byte, error) {
		path, label := passwordFile, "Repository"
		if source {
			label = "Source repository"
			if sourcePasswordFile != "" {
				path = sourcePasswordFile
			}
		}
		if path != "" {
			f, err := os.Open(path)
			if err != nil {
				return nil, fmt.Errorf("repository password file: %w", err)
			}
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, 65537))
			if err != nil || len(data) > 65536 {
				clear(data)
				return nil, errors.New("cannot read repository password file (maximum 64 KiB)")
			}
			return bytes.TrimSuffix(bytes.TrimSuffix(data, []byte("\n")), []byte("\r")), nil
		}
		prompt := terminalPasswordPrompt(cmd, "repository")
		if create {
			label = "New repository"
		}
		password, err := prompt(label + " password: ")
		if err != nil || !create {
			return password, err
		}
		again, err := prompt("Confirm repository password: ")
		defer clear(again)
		if err != nil || !bytes.Equal(password, again) {
			clear(password)
			if err != nil {
				return nil, err
			}
			return nil, errors.New("repository passwords do not match")
		}
		return password, nil
	}
}
