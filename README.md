# Vicar QQ

Build the QQ bridge with Go 1.26 and a C compiler.

```sh
go build -o vicar-qq ./cmd/vicar-qq
./vicar-qq config/vicar.example.json
```

Set the token, group ID, and service credentials named in the example configuration before starting the bridge. For its Portal Chat example, also supply `VICAR_PORTAL_REDIS_URL` and `VICAR_PORTAL_SUMMARY_TOKEN`.

[Deployment and usage](https://wiki.mcnb.dev/deploy/vicar) · [Vicar API](https://github.com/CoreMatch/MC-Contract/blob/main/docs/api/openapi/vicar-v1.yaml)
