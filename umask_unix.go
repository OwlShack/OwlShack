//go:build unix

package main

import "syscall"

// The database holds private keys and passwords, so files made here are the owner's alone.
func init() { syscall.Umask(0o077) }
