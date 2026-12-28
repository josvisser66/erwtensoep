// Package azuretest runs an isolated Azurite on loopback when requested.
package azuretest

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
)

const Account = "erwtentest"
const Container = "archives"
const URL = "azure://" + Account + "/" + Container + "/"

type Server struct {
	Endpoint, Key string
	Client        *container.Client
}

func Start(t testing.TB) Server {
	t.Helper()
	exe := os.Getenv("ERWTENSOEP_AZURITE")
	if exe == "" {
		t.Skip("set ERWTENSOEP_AZURITE to the azurite-blob executable to run Azure integration tests")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().(*net.TCPAddr)
	dir := t.TempDir()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("local-emulator-"), 4))
	cmd := exec.Command(exe, "--silent", "--disableTelemetry", "--location", dir, "--blobHost", "127.0.0.1", "--blobPort", strconv.Itoa(addr.Port))
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "AZURITE_ACCOUNTS=" + Account + ":" + key}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	listener.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process.Kill() == nil {
			<-done
		}
	})
	deadline := time.Now().Add(12 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("Azurite exited early: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("Azurite startup timeout")
		}
		conn, err := net.DialTimeout("tcp", addr.String(), time.Second)
		if err == nil {
			conn.Close()
			break
		}
	}
	server := Server{Endpoint: fmt.Sprintf("http://%s/%s", addr, Account), Key: key}
	credential, err := container.NewSharedKeyCredential(Account, key)
	if err != nil {
		t.Fatal(err)
	}
	server.Client, err = container.NewClientWithSharedKeyCredential(server.Endpoint+"/"+Container, credential, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err = server.Client.Create(ctx, nil); err != nil {
		t.Fatal(err)
	}
	return server
}
