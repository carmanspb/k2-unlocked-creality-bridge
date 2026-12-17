# Register your printer with Creality Cloud

## 1. Download your key

In the **Creality Cloud** app, sign in and open your device list. Tap **Add Device → Raspberry Pi → Create Raspberry Pi**, then **Download Key File**. Save the `.tk` file somewhere you can reach from your computer. Keep it private.

[Creality’s guide to downloading a key](https://www.crealitycloud.com/post-detail/63172fd43f0874f62b74f068)

## 2. Upload the key to your printer

Open your printer in **Fluidd** or **Mainsail**.

| If you use | Open |
| --- | --- |
| Fluidd | **Configuration → Configuration Files** |
| Mainsail | **Machine → Config Files** |

Open **`k2-unlocked-services`**. Drag the downloaded `.tk` file into that folder, beside `creality-bridge.cfg`. Leave the file name as it is. You don't need to open or edit either file.

## 3. Open Creality Bridge on the touchscreen

Tap the **gear** icon, select **Software**, then scroll down and tap **Creality Bridge**.

![Software tab with Creality Bridge at the bottom](../images/software.png)

Turn on **Creality Bridge** if it’s off.

![Creality Bridge switch before it is turned on](../images/bridge-off.png)

## 4. Register the printer

Tap **Register with Creality Cloud** and wait for the button to change.

![Register with Creality Cloud button below the three switches](../images/register.png)

When you see **Delete Creality Cloud registration**, your printer is registered. Leave that button alone. Bridge removes the uploaded key after saving the registration.

![Registered printer with the Creality Cloud switch still off](../images/registered.png)

## 5. Turn on Creality Cloud

Turn on **Creality Cloud** to allow remote access. You can switch it off again without losing your registration.

![Creality Cloud switched on](../images/cloud-on.png)

If the printer cannot find the key, check that there is exactly one `.tk` file in **`k2-unlocked-services`**. Close and reopen the Creality Bridge page, then try again.
