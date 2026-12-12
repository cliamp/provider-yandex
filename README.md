# Yandex Music for cliamp

Install this standalone WebAssembly provider with a cliamp build that supports external Wasm providers. The repository includes `yandex.wasm`.

```sh
cliamp plugins install cliamp/provider-yandex
cliamp plugins setup yandex
cliamp --provider yandex
```

Provide an OAuth token for your Yandex Music account. The plugin lists playlists, liked tracks and the personal wave. It also reports playback and synchronizes favorites. The account determines playback availability.

## Configuration

Use `[plugins.yandex]` in `config.toml` for ordinary settings. `cliamp plugins setup yandex` puts secret values in the plugin credential store. Restart cliamp after setup.

| Key | Storage |
|---|---|
| `token` | Credential store |

The module requests these permissions: `provider`, `http`, `credentials`. Inspect `plugin.json` for all features.

## Build and test

Use Go 1.26.11 and the cliamp CLI. The SDK and service code are in this repository. The build does not need a cliamp checkout.

```sh
make check
cliamp plugins install ./yandex.wasm
```

The unit tests use local fixtures and no personal account. To update an installation from GitHub, run `cliamp plugins update yandex`.

## License

The source derives from the cliamp provider. See [LICENSE](LICENSE).
