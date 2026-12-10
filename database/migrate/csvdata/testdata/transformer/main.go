// Command transformer is the exec transformer the csvdata specs run. Its
// options.mode selects a behavior; options.record names a file that receives
// a copy of the request each run, so specs can assert the contract and count runs.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/sqlglot-go/database/migrate/csvdata"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(3)
	}
}

func run() error {
	optionsFile := os.Getenv(csvdata.OptionsFileEnv)
	request, err := csvdata.ReadTransformRequest(optionsFile)
	if err != nil {
		return err
	}
	if record := request.Options["record"]; record != "" {
		indented, err := os.ReadFile(optionsFile)
		if err != nil {
			return err
		}
		var body bytes.Buffer
		if err := json.Compact(&body, indented); err != nil {
			return err
		}
		file, err := os.OpenFile(record, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		if _, err := file.Write(append(body.Bytes(), '\n')); err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
	}
	output := func(name, body string) error {
		return os.WriteFile(filepath.Join(request.OutputDir, name), []byte(body), 0o600)
	}
	switch request.Options["mode"] {
	case "fail":
		return fmt.Errorf("transformer refused %s", request.Transformer)
	case "text":
		return output("notes.txt", "not a CSV")
	default:
		var inputs []string
		for _, name := range request.Source.Files {
			body, err := os.ReadFile(filepath.Join(request.Source.Dir, name))
			if err != nil {
				return err
			}
			inputs = append(inputs, strings.TrimSpace(string(body)))
		}
		return output("Items.csv", "ID,Inputs\n1,"+strings.Join(inputs, "|")+"\n")
	}
}
