# Register your printer with Creality Cloud

You need a Creality Cloud account for remote access. If you only print on your local network with Creality Print, you can skip registration.

Before you begin, [configure Creality Bridge](../configuration.md) with your printer details.

## Get a TK file from Creality Cloud

The TK file is a device registration credential exported from the Creality Cloud.

1. Sign in to the Creality Cloud app with the account you want to use.
2. Open the device list and choose **Add Device**.
3. Select **Raspberry Pi**, then **Create Raspberry Pi**.
4. Tap **Download Key File** and save the `.tk` file somewhere private.

The location of **Add Device** can vary by app version. [Creality’s key-file instructions](https://www.crealitycloud.com/post-detail/63172fd43f0874f62b74f068)

Keep the file out of Git, logs, and issue attachments.

## Copy the key to the printer

Place exactly one `.tk` file beside `creality-bridge.cfg` in this folder on the printer.

```text
printer_data/config/k2-unlocked-services/
```

Keep the original filename. Any name ending in `.tk` or `.TK` works. Use a regular file directly in this folder. Anyone who can read the shared folder may be able to read the key.

## Register on the touchscreen

1. Open **Software → Creality Bridge**. If the page was already open, reopen it to refresh the key status.
2. Turn on **Creality Bridge**.
3. Tap **Register with Creality Cloud** and wait for the button to change to **Delete Creality Cloud registration**. That means Bridge has saved the registration.
4. Turn on **Creality Cloud** when you want remote access.

Bridge verifies the saved credentials before removing the imported key. If the screen reports that cleanup failed, remove the original key from the shared folder yourself. The printer keeps its credentials in private storage.

## If registration fails

- **Key not found** — Check that the file ends in `.tk`, is readable and sits next to the CFG. Bridge ignores subfolders and symbolic links. Reopen the page after copying it.
- **Multiple keys** — Move the other keys out of the folder, then reopen the page.
- **Registration failed** — Check the internet connection, printer details and Cloud region before trying again.

## Turn off access or remove registration

Turn off **Creality Cloud** to disconnect and keep the registration for later. To remove the saved credentials and media token from this printer, tap **Delete Creality Cloud registration** and confirm. This also stops Cloud and leaves Creality Print unchanged. Manage any account-side device binding separately in the Creality Cloud app.
