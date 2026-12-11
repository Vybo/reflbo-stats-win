# reflbo-stats

A small Windows tray app that serves this PC's sensors, as [HWiNFO](https://www.hwinfo.com) measures them, and Corsair iCUE's too, to [reflbo](https://github.com/Vybo/reflbo) desk displays on your home network. While the PC is on, a reflbo board can show its CPU and GPU load and temperatures, memory and network as numbers, history charts, bars and gauges. When the PC sleeps, the board goes back to its usual dashboards. It can also publish the same readings to your [Home Assistant](https://www.home-assistant.io), for its dashboards, automations and screens such as [Tessera](https://github.com/MaxGramser/homeassistant_espscreen).

<p><img src="docs/images/settings.png" width="560" alt="The settings page: HWiNFO's state, the readings the boards get with their ids, units, scale and range, and HWiNFO's readings to pick from"></p>

## What you need

- Windows 10 or 11, 64-bit.
- **HWiNFO Pro**, running with **Shared Memory Support** on (HWiNFO ▸ Settings ▸ Shared Memory Support). Sensors-only mode is enough. The free HWiNFO switches shared memory off after 12 hours.
- A reflbo board with firmware M7 or later, on the same network.
- Optionally **Corsair iCUE**, for the sensors only iCUE reads, such as an iCUE LINK cooler's coolant temperature and pump (below).

## Install and first start

1. Download `reflbo-stats.exe` from the [latest release](https://github.com/Vybo/reflbo-stats-win/releases/latest) and put it where it can stay, for example `C:\Tools\reflbo-stats\`.
2. Run it. The file isn't signed, so Windows SmartScreen may warn the first time: choose **More info ▸ Run anyway**.
3. Windows' firewall asks whether reflbo-stats may use the network. Allow it for **private networks**: the boards connect to it. If Windows has your home network marked Public, mark it Private (Settings ▸ Network & internet ▸ your network ▸ Private), or allow the app for public networks too.
4. The settings page opens in your browser (`http://127.0.0.1:47124/`). Tick the readings you want the boards to have, adjust them, and **Save**.
5. On reflbo's web page, open **PC** and enter the address, port and token the settings page shows under **Connection**.

The board looks for the PC at each sync. When it finds it, it can switch to sync mode Always on and to its PC preset; both are options on its PC page.

## The tray

- **Left-click:** opens the settings page.
- **Right-click:**
  - **Open settings**;
  - **Start with Windows**, which starts the app after you log in (off at first);
  - **Quit**, which tells the boards at once, so they return to their dashboards without waiting.
- **The icon:** a mark appears while HWiNFO isn't delivering readings (or iCUE, when you picked one of its readings), and a dot while a board is connected.
- **The tooltip:** HWiNFO's state, iCUE's when you picked one of its readings, the number of boards, and Home Assistant's state, for example `HWiNFO ok · iCUE ok · 2 board(s) · HA connected`.

## The readings

Each picked reading has:

- **Id:** how the board's presets name it, as `pc.<id>`: a-z, 0-9 and _, up to 15 characters. Renaming it means updating the presets that use it.
- **Label** and **unit:** what the board shows, up to 23 and 7 bytes.
- **Scale:** multiplies HWiNFO's value. `1/1024` turns MB into GB, and the unit follows it.
- **Decimals:** 0 to 3.
- **Min** and **max:** the usual range, where the board's bars, rings and gauges start. A % runs 0–100 unless you change it; leave both empty for an automatic chart.

Up to 32 readings. The board's PC preset fills its charts and bars from the first ones in the list, so put the ones you want there at the top.

## Corsair iCUE

While iCUE runs, its sensors appear on the settings page after HWiNFO's, in groups such as **iCUE: LINK System Hub** (an iCUE LINK cooler's coolant temperature and pump, the QX fans' temperatures and speeds), **iCUE: CPU** and **iCUE: GPU**. Pick them as you pick HWiNFO's; their names are the ones iCUE shows, including your renames. The app needs no administrator rights and nothing set up in it; iCUE's own SDK setting (iCUE ▸ Settings ▸ SDK) may need to be on.

- The app reads iCUE's sensors and nothing else: it never changes a profile, lighting or a fan curve.
- It reads them through the interface iCUE's own Stream Deck plugin uses, which Corsair doesn't document. An iCUE update may change it; the page then says the interface is unknown to the app, and HWiNFO's readings go on as before.
- An iCUE reading is empty while iCUE isn't running, and so are its board values and its sensor in Home Assistant (unknown there), whatever HWiNFO's state. HWiNFO not running doesn't affect it.
- iCUE's temperatures come in whole degrees; set a reading's decimals to 0 if you like.

## Home Assistant

The app can publish the picked readings to Home Assistant over MQTT, every 5 seconds by default.

**What you need:** an MQTT broker that HA uses, such as the Mosquitto broker app, with MQTT discovery on in HA's MQTT integration (it is by default).

**A login for this app alone.** Add one in the Mosquitto broker app's Logins. Where your broker has an ACL, limit the login to what it needs, with the device id the page shows (`In Home Assistant: device reflbo-stats-<id>.`):

- write on `homeassistant/device/reflbo-stats-<id>/config` and `reflbo-stats/<id>/#`;
- read on `homeassistant/device/reflbo-stats-<id>/config` and `homeassistant/status`.

**On the settings page,** under Home Assistant: the broker's address and port (1883), the login and password, how often to send (1–300 s), and the discovery prefix, which must match HA's own (`homeassistant`). Apply, then tick **Publish the readings to Home Assistant over MQTT**. The password is stored for your Windows user only (DPAPI), and the page never shows it again: leave the field empty to keep it. A new broker address, port or login needs the password again. The connection isn't encrypted: the login and the readings travel as plain TCP on your network, as the boards' do.

**What appears in HA:** one device named after the PC, with a sensor per picked reading, in the list's order, and an HWiNFO sensor (a diagnostic) that says `ok`, `not running`, `shm off` or `stale`. The readings are unavailable while the app is off or HWiNFO isn't delivering, and the whole PC shows as unavailable while nobody is logged in to Windows. Units are as the boards show them, so MB and GB are HWiNFO's binary ones, which HA treats as decimal: a converted statistic is about 2.4 % off. Renaming a reading's id or label keeps its entity and its history.

**Long-term statistics:** a unit you change with its scale (MB to GB, W to kW) keeps its statistics when HA knows the unit's class (temperatures, power, voltage, current, frequency, data sizes and rates). Any other unit change stops them until you settle it under Developer tools ▸ Statistics (Repairs lists it).

**HA's database:** HA writes a row whenever a value changes, up to 17 280 a day per reading at 5 s. A longer interval writes fewer; Tessera's graphs need the statistics, so don't exclude the sensors from the recorder.

**To stop:** untick Publish, which leaves the device in HA, unavailable. **Remove from Home Assistant** (a second click confirms) deletes the device and its entities in HA, and switches publishing off; their long-term statistics stay until you delete them under Developer tools ▸ Statistics. Deleting the device in HA itself also switches publishing off here; ticking Publish adds it back.

## When something isn't right

| The page says | What to do |
|---|---|
| HWiNFO isn't running | Start HWiNFO with Shared Memory Support on |
| Shared Memory Support is off | Turn it on in HWiNFO's Settings |
| HWiNFO has stopped updating | HWiNFO is paused, or the free version's 12 hours are up |
| iCUE isn't running | Start iCUE, if you want its readings; the app finds it within seconds. If iCUE is running, turn on its SDK setting (iCUE ▸ Settings ▸ SDK) |
| iCUE has stopped answering | iCUE is busy or hung; the app connects again by itself |
| This iCUE's interface is unknown to this app (…) | An iCUE update changed what the app reads; HWiNFO's readings go on. A newer reflbo-stats is needed for iCUE's |
| No board is connected | Check the address, port and token on reflbo's PC page, and that the firewall allows reflbo-stats on private networks |
| The boards can't reach this PC | Another program holds the LAN port: choose another under App and Apply, then enter it on reflbo's PC page |
| Can't reach *host*:*port* (Home Assistant) | Check the broker's address and port, and that the broker runs; the app keeps trying |
| The broker refused the login | Check the login and the password; the app tries again after 5 minutes, or as soon as you Apply a new login or password |
| The broker refused (code *N*) | See the broker's log; code 2 means it refused the app's client id |
| The connection was lost, trying again in *N* s | The PC slept or the broker restarted; the app reconnects by itself |
| The broker refused the subscriptions (check its ACL) | The login needs read on `homeassistant/status` and on its own config topic (above) |
| Deleted in Home Assistant: switch it on to add it again | The device was deleted in HA, which switched publishing off; tick Publish to add it back |
| config.json's Home Assistant settings can't be used (…) | The file was edited by hand: check the settings on the page and switch it on again |

The settings and a log live in `%APPDATA%\reflbo-stats\` (`config.json`, `log.txt`). **New token**, under Connection, disconnects every board until it gets the new one.

## For developers

```sh
go test ./... && node --test test/web/app.test.mjs   # on any system
go run ./cmd/reflbo-stats -demo -no-tray             # a plausible PC, served on this machine
scripts/build.sh                                     # dist/reflbo-stats.exe, cross-compiled
reflbo-stats.exe -dump hwinfo.bin                    # on the PC: HWiNFO's shared memory for the tests (log.txt says how it went)
ICUE_LIVE=1 go test ./internal/icue -run Live -v     # on a PC with iCUE: reads its sensors for a few seconds
```

[AGENTS.md](AGENTS.md) has the details; [docs/spec.md](docs/spec.md) the design. The protocol is reflbo's: its design spec, §12a.

## Licence

GPL-3.0-only: see [LICENSE](LICENSE) and [NOTICE](NOTICE). Versions up to commit `fef9fa7` were released under Apache-2.0.
