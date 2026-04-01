package main

import (
	httpping "httpping/internal"
	"os"
)

func main() {
	os.Exit(httpping.Run(os.Args[1:], os.Stdout, os.Stderr))
}
