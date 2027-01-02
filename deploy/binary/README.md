# Tollarch __TAG__

Each archive contains one executable. Check the archive against `SHA256SUMS.txt` on the [release page](https://github.com/caoergou/tollarch/releases/tag/__TAG__) before using it.

## Member CLI

Run `./tollarch version` and `./tollarch help` from the extracted directory. On Windows, use `.\tollarch.exe` in PowerShell. Ask your administrator for the gateway address, then follow the [client guide](https://github.com/caoergou/tollarch/blob/__TAG__/docs/guide/member-setup.md).

## Gateway server

Run `./tollarch-server version` to verify the build. To try simulated providers on your own computer, run the following command and open [the local demo](http://localhost:8080/).

```sh
./tollarch-server --demo -listen 127.0.0.1:8080
```

Keep the demo on loopback. Anyone who can reach it can make changes. Use fictional data only. Stop it with Ctrl+C to discard the demo data.

For a persistent deployment with built-in CLI downloads, use the Docker image in the [release instructions](https://github.com/caoergou/tollarch/releases/tag/__TAG__). The standalone server archive does not bundle the CLI downloads.
