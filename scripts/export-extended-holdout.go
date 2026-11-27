//go:build ignore

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sql-agent/internal/sqlagent"
	"sql-agent/internal/testlab"
)

func main() {
	for name, lab := range testlab.ExtendedHoldout() {
		directory := filepath.Join("data/testlab-v2", "sqlagent_lab_v2_"+name)
		catalog, err := sqlagent.LoadCatalog(filepath.Join(directory, "catalog.json"))
		if err != nil {
			panic(err)
		}
		if err := sqlagent.ValidateCases(lab.Cases, catalog, 200); err != nil {
			panic(err)
		}
		reference := append([]sqlagent.EvalCase{}, lab.Cases...)
		for i := range lab.Cases {
			lab.Cases[i].ExpectedResult = lab.Expected[lab.Cases[i].ID]
			lab.Cases[i].ReferenceSQL = ""
		}
		for file, value := range map[string]any{"holdout-cases.json": lab.Cases, "holdout-reference.json": reference} {
			p := filepath.Join(directory, file)
			if _, err := os.Stat(p); err == nil {
				panic("holdout already frozen")
			}
			data, _ := json.MarshalIndent(value, "", "  ")
			if err := os.WriteFile(p, append(data, '\n'), 0600); err != nil {
				panic(err)
			}
		}
		fmt.Println(name, len(lab.Cases), "held-out queries frozen")
	}
}
