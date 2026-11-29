# CFS and spool holder

CFS inventory, slot details, material edits, and filament movement use distinct message shapes. A slot is identified by `cId`. A CFS slot can use an ID such as `T1A`. The external spool holder can use `R1A` or `T0A`, depending on the profile.

## Inventory request and reply

```json
{"method":"get","params":{"cfsList":1}}
```

The inventory has four main areas.

| Field | Shape and purpose |
| --- | --- |
| `cfsList` | Array of boxes. A box carries `portList`, integer `humidity`, `drierState`, `sn`, `ac`, and `type`. |
| `portList` entries | `cId`, boolean `attach` and `selected`, numeric `filamentProgress`, string `filamentType`, `filamentsColor`, and `rfid`, plus state fields such as `state`, `editStatus`, and `rfidState`. |
| `rackFilament` | External spool details, or an empty object when no holder record is available. |
| `autoRefill` and `same_material` | Integer enabled flag and optional same-material groups. A group can contain material, color, a slot ID list, and type. |

An inventory result can be published as attributes. The stock-style query returns the inventory fields in the reply. The tested TK reply also includes an inventory object under `result`. A synthetic four-slot feed showed colors, levels, and humidity in the app. CFS temperature display and every controller state code remain unverified.

This example shows the inventory data with one populated slot.

```json
{
  "autoRefill": 1,
  "rackFilament": {},
  "cfsList": [
    {
      "humidity": 45,
      "drierState": 0,
      "sn": "EXAMPLE-BOX",
      "ac": 0,
      "type": "MF003",
      "portList": [
        {
          "cId": "T1B",
          "attach": true,
          "selected": false,
          "filamentProgress": 62,
          "filamentType": "PLA",
          "filamentsColor": "#3366FF",
          "rfid": "",
          "state": 0,
          "editStatus": 0,
          "rfidState": 0,
          "scrap": 0
        }
      ]
    }
  ]
}
```

## Box environment and dryer status

Humidity belongs to the box at `cfsList[].humidity`. In the app test, sending `45` displayed **45%** for the box. A slot and the external holder have no humidity field in this inventory format. Each attached box can report its own reading.

Supported controllers can also supply the optional `cfsList[].materialBinStatus` array. Each entry uses integer fields. The example is one entry from that array.

```json
{
  "addr": 1,
  "num": 0,
  "targetTemp": 0,
  "temperature": 30,
  "dryAndHumidity": 45,
  "totalTime": 0,
  "leftTime": 0,
  "mode": 0,
  "autoDryEnable": 0,
  "autoHumidityEnable": 0,
  "progress": 0,
  "humidityFanOn": 0
}
```

| Fields | Role |
| --- | --- |
| `addr`, `num` | Controller address and bin number |
| `temperature`, `targetTemp` | Bin temperature reading and target |
| `dryAndHumidity` | Controller humidity field inside the bin record. The outer `humidity` is the field confirmed in the app. |
| `totalTime`, `leftTime`, `progress` | Drying duration, remaining time, and progress fields. Time units and progress scale are unverified. |
| `mode`, `autoDryEnable`, `autoHumidityEnable`, `humidityFanOn` | Controller mode and automatic drying, humidity control, and fan fields. The full code sets are unverified. |

The box also reports `drierState` independently of the optional bin records. Its code meanings still need validation. A PC compatibility test sent `cfsTemp:30` and a separate `boxsInfo` temperature alias. The app displayed humidity only. Chamber temperature belongs to a separate printer message. Dryer command names such as `dryBox`, `autoDry`, `autoHum`, and `dryPause` are known, but their request values and outcomes are still unverified.

## Slot readings and refill groups

`attach` indicates filament attachment and `selected` indicates slot selection. The inventory keeps these as separate booleans. `filamentProgress` is a numeric level field. `remaining_length` is optional and its unit is unverified. The stock format omits it at or below 0.1. `state`, `editStatus`, `rfidState`, and `scrap` are integer fields. Their code sets are incomplete. The external spool holder uses the slot-shaped material fields and omits `scrap`.

`autoRefill` reports whether refill is enabled. The optional `same_material` array reports groups of compatible slots. One verified group shape is positional.

```json
{"autoRefill":1,"same_material":[["PLA","#FFFF0000",["T1A","T1D"],"PLA"]]}
```

The four entries are the material key, color, slot ID array, and material type. This message reports settings and grouping. The conditions and timing for a physical spool change still need validation.

## Read or edit a slot

```json
{"method":"get","params":{"cId":"T1B"}}
```

The detail includes `cId`, `editStatus`, and the material fields below. The edit sends the material fields together for the same slot. Nozzle limits and pressure advance use strings in this message.

```json
{
  "method": "set",
  "params": {
    "cId": "T1B",
    "cBrandName": "Example",
    "name": "Blue PLA",
    "filamentType": "PLA",
    "filamentsColor": "#3366FF",
    "nozzleTempMin": "190",
    "nozzleTempMax": "220",
    "cPressureAdvance": "0.04"
  }
}
```

| Action | Request |
| --- | --- |
| Read RFID again | `{"method":"set","params":{"cId":"T1B","cRFIDRefresh":1}}` |
| Load filament | `{"method":"set","params":{"feed":1,"feedStateTemp2":210,"cId":"T1B"}}` |
| Unload filament | `{"method":"set","params":{"feed":0,"feedStateTemp2":210,"cId":"T1B"}}` |
| Read CFS settings | `{"method":"get","params":{"cfsInfo":1}}` |
| Enable automatic refill | `{"method":"set","params":{"autoRefill":1}}` |
| Disable automatic refill | `{"method":"set","params":{"autoRefill":0}}` |

RFID and feed requests have acknowledgments and later state changes. Inventory shows attachment, selection, and RFID state. `feedState` reports activity. A terminal activity code can also follow cleanup after failure, so it does not by itself establish successful loading. Slot edits, refill changes, and filament operations have PC coverage. Full physical backend behavior and all app views still need validation.

For print-time assignment payloads, see [Start a local print](print-files.md#start-a-local-print).

## Follow the reply and state change

| Operation | Correlated reply | Observed or PC-tested follow-up |
| --- | --- | --- |
| Inventory | Stock inventory is data-only. TK adds `code:0` and a `result` copy of the inventory fields. | Inventory attributes show box humidity, slot colors and levels, the selected slot, and automatic-refill state. The app displayed the simulated colors, levels, and humidity. |
| Slot details | Stock returns the detail fields directly. TK adds `code:0` and a `result` copy. | PC tests checked the returned ID against the requested slot. The app sent the detail query. |
| Edit material | Control acknowledgment | PC tests exercised a complete eight-field update, followed by a detail read that reflected the new fields. |
| RFID refresh | Control acknowledgment | PC app tests showed the slot enter an activity state, then return to idle. That transition confirms the fixture lifecycle. A new physical tag value requires a subsequent RFID reading. |
| Load or unload | Control acknowledgment | PC tests showed load selecting the slot and unload clearing the selection. `feedState` is activity, while the inventory reports the resulting selection. |
| Refill toggle | Control acknowledgment | PC tests checked a later `autoRefill` attribute and the next inventory reply. A configuration update is separate from the eventual spool swap. |

The PC app settings query returned the fields below. Its TK reply also included `code:0` and a `result` copy.

```json
{"autoRefill":1,"cAutoFeed":0,"cSelfTest":0,"cAutoUpdateFilament":0,"cfsName":"MF003"}
```

PC tests exercised integer 0/1 requests for `cAutoFeed` and `cSelfTest`. The settings fields describe distinct options. They do not establish dryer support.

## Native Moonraker inventory

The bridge detects CFS through the backend’s versioned `box` object. The bridge publishes live inventory with printer status and handles `get cfsList` using a fresh backend query. It forwards the refill toggle to the native CFS runout-swap setting. The controller owns material matching and the eventual spool change. Cloud inventory also reports `same_material` groups for attached physical slots with matching material and color and a positive reported level. These groups describe inventory even when automatic refill is off.

The native inventory provides box humidity and optional box temperature, per-slot material and color, the selected slot, and optional RFID percentage. A native percentage of 62 is represented as `filamentProgress: 0.62` in the TK report. A missing reading stays absent. The external holder's existence does not establish that a spool is attached. The native backend currently supplies no vendor RFID identifier or dryer activity code through this inventory path.

Slot details, RFID refresh, and load/unload use the shared native CFS API through Moonraker. Cloud acknowledges an accepted submission. Inventory reports the resulting slot selection independently. The API supplies a topology value with each new operation and a revision for each profile update, so a stale update fails instead of overwriting a changed slot.

RFID refresh has no native progress percentage. The `box_api` result can report outcomes such as `applied`, `no_tag`, or `unmapped` once the read and metadata handling resolve. `filamentProgress` describes spool level. The PC emulator used slot `state:1` while a simulated read was pending and returned it to `0` afterward. The bridge reproduces this transition when a physical slot supplies `rfid_refresh_active`, as the PC emulator does. The app’s display and any separate meaning for `rfidState` still need verification.

The PC emulator mirrors the reference slot editor and returns its nozzle range, pressure advance, and edit status. Edits to the nozzle range and pressure advance round-trip when the backend profile advertises all three fields. Native profile edits support material, name, brand, and RGB color. The shared API cannot store per-slot nozzle minimum, nozzle maximum, or pressure advance. Send empty strings for those three fields when editing a native profile. A request with a value for any unsupported field is rejected before the profile changes.

The bridge includes the native material profile's `cBrandName` and `name` when available in the slot or external holder inventory. These fields come from backend readback, so an acknowledged edit still needs a later inventory update before the new values appear.

In a feed request, an omitted `cId` selects the external spool holder. An omitted or zero `feedStateTemp2` leaves the target temperature to the native filament API. A supplied slot or temperature must still pass validation.

With native CFS status enabled, a running Moonraker load or change reports `feedState:1`, and a running unload reports `feedState:11`. The bridge reports `0` when the operation ends. This is a coarse activity signal. Check the selected slot to confirm the result. Detailed native step-to-Cloud codes remain unverified.

When the backend provides an explicit operation percentage and target, the bridge also publishes `feedStateProgress` and `feedStateTemp2`. The PC emulator supplies both and reproduces the reference's 0% while active and 100% after completion. A native step's travelled distance describes that step, so the bridge leaves the overall percentage absent when the backend reports only step-level progress.

The PC emulator exposes preloading settings through the Moonraker-style `box.cloud_cfs_settings` field. The bridge includes those values in `cfsInfo`. With the stock K2 peripheral profile and native CFS enabled, it forwards `cAutoFeed` and `cSelfTest` writes through the reference's bounded preloading commands when the backend advertises the corresponding fields. `cAutoUpdateFilament` is read-only through this interface. The native Klipper backend currently does not advertise these extra settings.


## OpenKlipper inventory

With the `k2-openklipper` backend profile, the bridge can read an OpenKlipper backend that exposes `k2_cfs` and `hark_cfs_slots`. It uses the controller for online state, selection, humidity, and temperature, and the slot object for filament profiles. It reports slots A–D as T1A–T1D and slot E as the external holder. Inventory and slot-detail requests are read-only for this backend. Refill, RFID refresh, material edits, and load/unload require separate command mappings.
