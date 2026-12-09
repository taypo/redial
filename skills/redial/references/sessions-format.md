# The sessions file

`~/.config/redial/sessions` (or `$XDG_CONFIG_HOME/redial/sessions`) is an
ssh_config file. Read and written without a change, it stays byte for byte
the same; a change touches only the block it is about (and the blank line
that separates it from its neighbours), so comments, order and indentation
elsewhere survive. With sync set up it is a symbolic link
into `~/.local/share/redial/sync`; write through the link, never replace it.

## Hosts and folders

```
Host work/azure/web-1
    HostName 10.0.0.4
    User azureuser
    Port 2222
```

The name before the last `/` is the folder. The order of blocks is the order
in the TUI. Names must not contain whitespace or any of `" * ? ! @ , # = \`,
must not start with `-`, and must not have empty segments (`a//b`).

## Folder defaults

```
Host work/*
    User deploy
    ProxyJump bastion
```

A host under `work/` (at any depth) gets these options unless it sets them
itself. Options ssh adds up instead (`IdentityFile`, `LocalForward`,
`RemoteForward`, `DynamicForward`, `SendEnv`, `SetEnv`, `CertificateFile`)
collect from the host and every matching folder. When several folder blocks match, the nearest folder wins
(`work/azure/*` before `work/*`), then other wildcard blocks in file order.
`Include` and `Match` are never applied, nor options above the first `Host`
line. Note that ssh itself, reading this file through `Include`, takes the
first value it meets in file order instead of the nearest folder.

## Editing by hand

Edit only the block you mean to change and leave the rest of the file
untouched. To rename a host, change its `Host` line; to rename a folder,
change the prefix of every host in it and of its `Host <folder>/*` block. Run
`redial list --json` afterwards to check the result.
