package contracts_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/ssh"
)

func TestBuildCommandBasicAndStructuredOptions(t *testing.T) {
	got, err := ssh.BuildCommand(terminal.SSHSpec{
		Host:         "prod.example.com",
		User:         "deploy",
		Port:         2222,
		IdentityFile: "/home/dev/.ssh/id_ed25519",
		ExtraArgs: []string{
			"-J", "ops@bastion.example.com:2200",
			"-F", "/home/dev/.ssh/custom_config",
			"-o", "ServerAliveInterval=60",
			"-o", "StrictHostKeyChecking=accept-new",
			"-t",
		},
	})
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{
		"ssh",
		"-p", "2222",
		"-i", "/home/dev/.ssh/id_ed25519",
		"-J", "ops@bastion.example.com:2200",
		"-F", "/home/dev/.ssh/custom_config",
		"-o", "ServerAliveInterval=60",
		"-o", "StrictHostKeyChecking=accept-new",
		"-t",
		"--",
		"deploy@prod.example.com",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv =\n  %v\nwant:\n  %v", got, want)
	}
	for _, arg := range got {
		if strings.Contains(strings.ToLower(arg), "neowarp-runner") {
			t.Fatalf("native OpenSSH command must not depend on neowarp-runner: %v", got)
		}
	}
}

func TestBuildCommandWithOptionsAndRemoteDir(t *testing.T) {
	t.Run("interactive RemoteDir forces -t and quotes safely", func(t *testing.T) {
		got, err := ssh.BuildCommandWithOptions(
			terminal.SSHSpec{
				Host:      "devbox",
				RemoteDir: `/srv/o'brien/$(id); rm -rf /`,
			},
			ssh.Options{
				ProxyJump:  "jump1,alice@[2001:db8::1]:2222",
				ConfigFile: "/etc/ssh/dev_config",
				SSHOptions: []string{"ForwardAgent=yes", "ConnectTimeout=10"},
			},
		)
		if err != nil {
			t.Fatalf("BuildCommandWithOptions: %v", err)
		}
		want := []string{
			"ssh",
			"-t",
			"-J", "jump1,alice@[2001:db8::1]:2222",
			"-F", "/etc/ssh/dev_config",
			"-o", "ForwardAgent=yes",
			"-o", "ConnectTimeout=10",
			"--",
			"devbox",
			`cd -- '/srv/o'\''brien/$(id); rm -rf /' && exec "${SHELL:-/bin/sh}" -l`,
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("argv =\n  %v\nwant:\n  %v", got, want)
		}
	})

	t.Run("tilde RemoteDir expands remote HOME safely", func(t *testing.T) {
		got, err := ssh.BuildCommand(terminal.SSHSpec{
			Host:      "2001:db8::5",
			RemoteDir: "~/my work/app",
		})
		if err != nil {
			t.Fatalf("BuildCommand: %v", err)
		}
		last := got[len(got)-1]
		wantLast := `cd -- "$HOME"/'my work/app' && exec "${SHELL:-/bin/sh}" -l`
		if last != wantLast {
			t.Fatalf("remote command = %q, want %q", last, wantLast)
		}
	})

	t.Run("discrete RemoteCommand tokens with ForceTTY", func(t *testing.T) {
		got, err := ssh.BuildCommandWithOptions(
			terminal.SSHSpec{
				SSHBinary: `C:\Windows\System32\OpenSSH\ssh.exe`,
				Host:      "gpu-01",
			},
			ssh.Options{
				ForceTTY:      true,
				RemoteCommand: []string{"tmux", "attach", "-t", "main"},
			},
		)
		if err != nil {
			t.Fatalf("BuildCommandWithOptions: %v", err)
		}
		want := []string{
			`C:\Windows\System32\OpenSSH\ssh.exe`,
			"-t",
			"--",
			"gpu-01",
			"tmux", "attach", "-t", "main",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("argv = %v, want %v", got, want)
		}
	})

	t.Run("RemoteDir combined with RemoteCommand quotes each token", func(t *testing.T) {
		got, err := ssh.BuildCommandWithOptions(
			terminal.SSHSpec{
				Host:      "buildbox",
				RemoteDir: "/var/builds",
			},
			ssh.Options{
				RemoteCommand: []string{"go", "test", "./..."},
			},
		)
		if err != nil {
			t.Fatalf("BuildCommandWithOptions: %v", err)
		}
		last := got[len(got)-1]
		wantLast := `cd -- '/var/builds' && 'go' 'test' './...'`
		if last != wantLast {
			t.Fatalf("remote command = %q, want %q", last, wantLast)
		}
	})
}

func TestBuildCommandInjectionRejection(t *testing.T) {
	tests := []struct {
		name    string
		spec    terminal.SSHSpec
		opts    ssh.Options
		wantErr error
	}{
		{
			name:    "empty host",
			spec:    terminal.SSHSpec{},
			wantErr: ssh.ErrInvalidHost,
		},
		{
			name:    "leading dash option injection in host",
			spec:    terminal.SSHSpec{Host: "-oProxyCommand=calc.exe"},
			wantErr: ssh.ErrInvalidHost,
		},
		{
			name:    "shell metacharacter in host",
			spec:    terminal.SSHSpec{Host: "example.com;rm -rf /"},
			wantErr: ssh.ErrInvalidHost,
		},
		{
			name:    "at-sign smuggling in host",
			spec:    terminal.SSHSpec{Host: "alice@example.com"},
			wantErr: ssh.ErrInvalidHost,
		},
		{
			name:    "leading dash in user",
			spec:    terminal.SSHSpec{Host: "example.com", User: "-oProxyCommand=id"},
			wantErr: ssh.ErrInvalidUser,
		},
		{
			name:    "shell injection in user",
			spec:    terminal.SSHSpec{Host: "example.com", User: "alice$(id)"},
			wantErr: ssh.ErrInvalidUser,
		},
		{
			name:    "port out of range",
			spec:    terminal.SSHSpec{Host: "example.com", Port: 70000},
			wantErr: ssh.ErrInvalidPort,
		},
		{
			name:    "negative port",
			spec:    terminal.SSHSpec{Host: "example.com", Port: -22},
			wantErr: ssh.ErrInvalidPort,
		},
		{
			name:    "forbidden ProxyCommand in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "ProxyCommand=sh -c id"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden attached ProxyCommand in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-oProxyCommand=id"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden LocalCommand space form",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "LocalCommand calc.exe"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden PermitLocalCommand",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "PermitLocalCommand=yes"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden RemoteCommand",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "RemoteCommand=id"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden KnownHostsCommand",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "KnownHostsCommand=id"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden Include directive",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "Include=/tmp/evil.conf"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "forbidden PKCS11Provider",
			spec:    terminal.SSHSpec{Host: "example.com"},
			opts:    ssh.Options{SSHOptions: []string{"PKCS11Provider=/tmp/evil.so"}},
			wantErr: ssh.ErrForbiddenOption,
		},
		{
			name:    "option injection nested inside ProxyJump",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-J", "-oProxyCommand=id"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "option injection nested inside -o ProxyJump",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-o", "ProxyJump=-oProxyCommand=id"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "positional target hijacking in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"attacker.invalid"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "double dash terminator smuggling in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"--", "attacker.invalid"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "dangling value flag in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-J"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "unsupported flag in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-S", "/tmp/ctrl"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "duplicate -p port in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", Port: 22, ExtraArgs: []string{"-p", "2222"}},
			wantErr: ssh.ErrInvalidPort,
		},
		{
			name:    "duplicate -l user in ExtraArgs",
			spec:    terminal.SSHSpec{Host: "example.com", User: "alice", ExtraArgs: []string{"-l", "bob"}},
			wantErr: ssh.ErrInvalidUser,
		},
		{
			name:    "conflicting -t and -T",
			spec:    terminal.SSHSpec{Host: "example.com", ExtraArgs: []string{"-t", "-T"}},
			wantErr: ssh.ErrInvalidArg,
		},
		{
			name:    "newline injection in RemoteDir",
			spec:    terminal.SSHSpec{Host: "example.com", RemoteDir: "/tmp\nid"},
			wantErr: ssh.ErrInvalidRemoteDir,
		},
		{
			name:    "NUL injection in IdentityFile",
			spec:    terminal.SSHSpec{Host: "example.com", IdentityFile: "/tmp/key\x00"},
			wantErr: ssh.ErrInvalidPath,
		},
		{
			name:    "leading dash in IdentityFile",
			spec:    terminal.SSHSpec{Host: "example.com", IdentityFile: "-oProxyCommand=id"},
			wantErr: ssh.ErrInvalidPath,
		},
		{
			name:    "leading dash in SSHBinary",
			spec:    terminal.SSHSpec{Host: "example.com", SSHBinary: "-evil"},
			wantErr: ssh.ErrInvalidBinary,
		},
		{
			name:    "newline in RemoteCommand",
			spec:    terminal.SSHSpec{Host: "example.com"},
			opts:    ssh.Options{RemoteCommand: []string{"echo", "ok\nid"}},
			wantErr: ssh.ErrInvalidArg,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			argv, err := ssh.BuildCommandWithOptions(tc.spec, tc.opts)
			if err == nil {
				t.Fatalf("expected error %v, got argv %v", tc.wantErr, argv)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want errors.Is(_, %v)", err, tc.wantErr)
			}
		})
	}
}
