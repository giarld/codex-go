# codex-go

English | [简体中文](README.zh-CN.md)

Use one model picker in the Codex desktop app and CLI for your primary account, other ChatGPT subscriptions, and third-party providers. In the local dashboard, you can rename, reorder, or hide models, check subscription limits, and review up to 72 hours of usage.

**Codex connects directly to the official service by default.** Installing or opening codex-go does not change that. Requests pass through the local gateway only after you confirm the change under **Integration**.

## Download and install

Download the installer for your platform from the [latest release](https://github.com/giarld/codex-go/releases/latest). Each installer comes with a matching `.sha256` file so you can verify the download.

| Platform | Installation |
| --- | --- |
| Windows x64 | Run the `.msi`. Check `创建桌面快捷方式` if you want a desktop shortcut. Open codex-go from the Start menu. The installer is unsigned. |
| macOS 13 or later (Apple Silicon and Intel) | Open the `.dmg`, drag `codex-go.app` to Applications, eject the disk image, then open the app. It is locally signed and not notarized by Apple. Allow Keychain access if prompted on first launch. |

The dashboard opens in your browser. **Select English in the upper-right corner** to switch from Simplified Chinese. The codex-go menu in the Windows system tray or macOS menu bar switches to English too. The gateway remembers your choice after a restart. Select **中文** to switch back.

To reopen the dashboard, select **Open dashboard** from the codex-go icon in the system tray or menu bar. On macOS you can also open the app again. Closing the browser tab leaves the gateway running.

## First steps

Sign in to your primary account in Codex and check that the official models appear. If you only want to customize that list, choose which models to show and arrange them under **Models**, then skip to [Connect Codex](#connect-codex). You do not need another account or a provider.

### Link another ChatGPT subscription

1. Select **Accounts → Link account** and enter a name to identify the account’s models.
2. Select **Sign in to Codex**. Choose the account and workspace on the official sign-in page. Return to the dashboard, verify the email address and workspace, and select **Confirm link**.
3. Under **Models**, choose which models to show and arrange them. Inference, image generation, and image editing use the selected account’s subscription or credits.

**Image editing:** Edit the original image in a conversation that uses the same account. If the sign-in expires, access is denied, or you reach a limit, the gateway does not fall back to your primary account. Start a new turn after restarting the gateway or updating the unified catalog.

Under **Models → Reasoning and speed**, look for **Fast**. Availability can differ between accounts even for the same model. Select a supported model, then use the desktop speed menu or `/fast` in the CLI. The gateway does not enable Fast automatically. It may use more of your allowance or credits.

### Add a third-party provider

1. Select **Providers → Add provider**. Enter the provider’s API base URL and its own API key, then check **Enable provider**. The provider must support the Responses API and streaming.
2. Select **Fetch models**, check the models you want, and select **Add selected models**. If the provider does not list models, use **Add manually**.
3. Check that the models are enabled, then select **Save configuration**.

### Connect Codex

Wait for active tasks to finish. Under **Integration**, review the configuration path and proposed changes. Select **Back up and connect** and confirm. If already connected, select **Update unified catalog** instead. **Fully quit and reopen Codex**, then select a model in the desktop model picker or with `/model` in the CLI.

Use separate conversations for different accounts. Start with a new chat that contains no sensitive information. When you switch accounts or providers, the new service may receive conversation history, images, code, and tool results. Third-party providers may charge for requests. If switching returns `409`, switch back to the original model, prepare and review a text summary, and use it to start a new chat.

## Everyday use

- **Limits and usage:** Under **Accounts**, refresh limits for your primary or linked accounts. Select a usage bar for details and reset times. Under **Usage**, compare requests, token counts, and cache hit rates over the last 1, 24, or 72 hours. Direct connections bypass the gateway and are not counted.
- **Request timing:** Select a linked account’s usage bar and expand **Forwarding time** to see handshake, first text, and tool call timing for the last completed request, along with connection reuse and caching details.
- **Start at login:** Turn this on under **Overview** and confirm. It is off by default. When enabled, the gateway starts in the background at login without opening a browser.
- **Update models:** Hidden models move to the end of the list and return to their previous positions when shown again. After adding, renaming, reordering, or hiding models, update the unified catalog and restart Codex. Switching between models already in the list does not require a restart.
- **Protect credentials:** Never enter official sign-in credentials in a third-party API key field. Do not share dashboard sign-in links, configuration files, or backups.

## Restore the direct connection

Integration is experimental. **Switching to an official model or stopping the gateway does not restore the direct connection.** Keep the gateway running while connected, or Codex may lose access to models.

Switch back to an official model and quit Codex. In the dashboard, select **Integration → Restore direct connection**, confirm, then reopen Codex.

If the dashboard will not open, quit Codex and run the offline restore command for your installation. Reopen Codex when it finishes.

**Windows (PowerShell)**

```powershell
& "$env:LOCALAPPDATA\codex-go\codex-go.exe" restore
```

**macOS (Terminal)**

```sh
/Applications/codex-go.app/Contents/MacOS/codex-go restore
```

## Update or uninstall

- **Check for updates:** Opening the dashboard triggers an anonymous check for stable releases on GitHub. If **Update** appears beside **Running**, select it to download the installer for your platform. It does not stop the gateway or install the update automatically. The GitHub icon opens the project repository.
- **Update:** Wait for active tasks to finish. In the tray or menu bar, select **Stop gateway and quit → Confirm stop**, then install the new version. If upgrading from 0.6.7 or earlier, select **Refresh models** for each linked account under **Accounts**, then **Integration → Update unified catalog**. Fully quit and reopen Codex. Refreshing limits alone does not update Fast availability.
- **Uninstall:** First restore the direct connection, turn off **Start at login**, and stop the gateway. On Windows, uninstall from the Start menu. On macOS, open `卸载 codex-go` from the disk image. Uninstalling keeps your local configuration and backups.

---

codex-go is a third-party tool for Codex users. The project has not yet specified a license for its own code. See [third-party license notices](third_party/).
