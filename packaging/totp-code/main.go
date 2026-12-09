package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/pquerna/otp/totp"
)

// Native smoke client: read the synthetic secret from stdin, not argv or logs.
func main() {
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 1025))
	var request struct {
		Secret string `json:"secret"`
		At     int64  `json:"at"`
	}
	if err != nil || len(input) > 1024 || json.Unmarshal(input, &request) != nil || len(request.Secret) > 128 || request.At <= 0 {
		fmt.Fprintln(os.Stderr, "Invalid synthetic OTP request")
		os.Exit(2)
	}
	code, err := totp.GenerateCode(request.Secret, time.Unix(request.At, 0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "Cannot generate synthetic OTP")
		os.Exit(2)
	}
	fmt.Println(code)
}
