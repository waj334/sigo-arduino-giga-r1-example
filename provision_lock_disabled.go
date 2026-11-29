//go:build !atecc_lock

package main

// Test/default firmware never sends a hardware Lock command.
const allowATECCLock = false
