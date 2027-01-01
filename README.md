# Yandex Music for cliamp

Install this standalone WebAssembly provider with a cliamp build that supports external Wasm providers. The repository includes `yandex.wasm`.

You install plugins at your own risk. Review the source and permissions before you approve a plugin.

```sh
cliamp plugins install cliamp/provider-yandex
cliamp setup yandex
cliamp --provider yandex
```

Provide an OAuth token for your Yandex Music account. The plugin lists playlists, liked tracks and the personal wave. It also reports playback and synchronizes favorites. The account determines playback availability. When nothing follows the track that is playing, including after shuffle reorders the list, the plugin fetches the next batch and appends it.

## Configuration

Open `cliamp setup` and select **Yandex Music** under **Provider Plugins**. Press `Ctrl+S` to save. Press `p` to open the provider or `d` to make it your startup source.

Use `[plugins.yandex]` in `config.toml` for ordinary settings. `cliamp setup yandex` puts secret values in the plugin credential store. Restart cliamp after setup.

| Key | Storage |
|---|---|
| `token` | Credential store |

The module requests these permissions: `provider`, `http`, `credentials`, `control`. `control` appends the next wave batch to the playing queue. Inspect `plugin.json` for all features.

## Build and test

Use Go 1.26.11 and the cliamp CLI. `plugin.json` declares settings and permissions. The build embeds `setup.json` with the form hints and rules. The SDK and service code are in this repository. The build does not need a cliamp checkout.

```sh
make check
cliamp plugins install ./yandex.wasm
```

The unit tests use local fixtures and no personal account. To update an installation from GitHub, run `cliamp plugins update yandex`.

## Credits

[@lkaliturin220-svg](https://github.com/lkaliturin220-svg) built the original Yandex Music provider in cliamp before the move to WebAssembly. See [bjarneo/cliamp#398](https://github.com/bjarneo/cliamp/pull/398).

Additional contributors in cliamp before the move to WebAssembly:

- Sergei Zhukov, [@srgrsj](https://github.com/srgrsj), fixed string and numeric artist IDs in [bjarneo/cliamp#509](https://github.com/bjarneo/cliamp/pull/509).
- [@savcheg](https://github.com/savcheg) added liked-track favorite sync in [bjarneo/cliamp#758](https://github.com/bjarneo/cliamp/pull/758).

## License

The source derives from the cliamp provider. See [LICENSE](LICENSE).
