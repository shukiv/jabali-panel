package models

import "testing"

func TestIsLocalhostName(t *testing.T) {
	for _, host := range []string{"LOCALHOST", "localhost.", "a.localhost", "A.LocalHost."} {
		if !IsLocalhostName(host) {
			t.Errorf("%q should be local", host)
		}
	}
	for _, host := range []string{"notlocalhost", "localhost.example", "localhost.."} {
		if IsLocalhostName(host) {
			t.Errorf("%q should be remote", host)
		}
	}
}
