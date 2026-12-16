package prootruntime

import (
	"encoding/hex"
	"errors"
	"strings"
)

var ErrUnsupported = errors.New("proot runtime requires Linux or Android")
var ErrArguments = errors.New("invalid proot arguments")

type Result struct {
	InstanceID   string `json:"instance_id,omitempty"`
	State        string `json:"state"`
	TreeReleased bool   `json:"tree_released"`
	ReturnCode   *int   `json:"return_code,omitempty"`
	Error        string `json:"error,omitempty"`
}

func validID(id string) bool {
	_, err := hex.DecodeString(id)
	return err == nil && len(id) == 32 && strings.ToLower(id) == id
}

func validateResult(result Result) error {
	if !validID(result.InstanceID) || len(result.Error) > 2048 {
		return errors.New("invalid runtime instance identity or error")
	}
	switch result.State {
	case "starting", "running", "stopping", "unknown":
		if result.TreeReleased || result.ReturnCode != nil {
			return errors.New("nonterminal runtime claims a released tree")
		}
	case "stopped":
		if !result.TreeReleased || result.ReturnCode == nil || result.Error != "" {
			return errors.New("runtime stop lacks terminal evidence")
		}
	case "failed":
		if !result.TreeReleased || result.Error == "" {
			return errors.New("runtime failure lacks terminal evidence")
		}
	default:
		return errors.New("invalid runtime state")
	}
	return nil
}
