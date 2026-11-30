/*
Copyright 2026 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"path/filepath"
	"syscall"
	"testing"
)

func TestAcquireProcessLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tlshd.lock")
	first, acquired, err := acquireProcessLock(path, false)
	if err != nil {
		t.Fatalf("acquire first lock: %v", err)
	}
	if !acquired {
		t.Fatal("first process did not acquire the lock")
	}
	defer first.Close()

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, first.Fd(), syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatalf("get lock descriptor flags: %v", errno)
	}
	if flags&syscall.FD_CLOEXEC != 0 {
		t.Fatal("lock descriptor must remain open across exec")
	}

	second, err := syscall.Open(path, syscall.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open second descriptor: %v", err)
	}
	defer syscall.Close(second)
	if err := syscall.Flock(second, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		t.Fatal("second process unexpectedly acquired the lock")
	}
}

func TestNonBlockingProcessLockReportsExistingOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tlshd.lock")
	first, acquired, err := acquireProcessLock(path, false)
	if err != nil {
		t.Fatalf("acquire first lock: %v", err)
	}
	if !acquired {
		t.Fatal("first process did not acquire the lock")
	}
	defer first.Close()

	second, acquired, err := acquireProcessLock(path, true)
	if err != nil {
		t.Fatalf("try second lock: %v", err)
	}
	if acquired {
		second.Close()
		t.Fatal("second process unexpectedly acquired the lock")
	}
	if second != nil {
		t.Fatal("non-blocking lock attempt returned a file without ownership")
	}
}
