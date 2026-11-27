package main

import (
	"flag"
	"fmt"
	"log"
	"sql-agent/internal/bootstrap"
	"sql-agent/internal/project"
)

func main() {
	var options bootstrap.Options
	root := flag.String("root", "", "standalone SQL Agent project directory")
	flag.StringVar(&options.Catalog, "catalog", "", "reviewed catalog to copy into config/catalog.json")
	flag.StringVar(&options.Subject, "subject", "local-admin", "identity bound to the new API key")
	flag.StringVar(&options.Role, "role", "admin", "server-side role bound to the new API key")
	flag.StringVar(&options.TokenPath, "key-out", "data/local-admin-token.txt", "new local token file; never printed")
	flag.BoolVar(&options.AddKey, "add-key", false, "append a new API key to the existing credential file")
	flag.Parse()
	if err := project.Enter(*root); err != nil {
		log.Fatal(err)
	}
	if err := bootstrap.Setup(options); err != nil {
		log.Fatal(err)
	}
	fmt.Println("Standalone configuration is ready. API key material stays in the selected local token file; existing .env files are preserved.")
	fmt.Println("Browser administrator login: data/local-admin-login.txt (created once; password is not printed).")
}
