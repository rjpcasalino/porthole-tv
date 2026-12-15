<p align="center">
  <img src="assets/logo.svg" alt="porthole-tv — OTA & Internet TV for Touchscreen Linux & Pi" width="720">
</p>

# porthole-tv

Touchscreen-friendly OTA Broadcast TV & Internet TV launcher and `mpv` controller for Linux laptops and Raspberry Pi kiosks.

## Features
- **Live OTA Broadcast TV** (via Tvheadend) and **Internet TV / IPTV** with Jellyfin EPG show-title merging
- **Touchscreen-first UI** with live `mpv` OSD, VOD seek bar, CC/subtitles toggle, and Details HUD
- **Lossless live stream recording** (`stream-record`) with 2 GB low-disk auto-stop, Recordings tab, and one-tap SCP archive to `bufflehead`

## How It Works (Raspberry Pi 4B Kiosk)
The `porthole` Raspberry Pi 4B 7" touchscreen kiosk itself is declaratively configured in NixOS via **[`pi4B.nix`](https://github.com/rjpcasalino/pie/blob/master/pi4B.nix)** (Sway + Waybar touchscreen top bar + `mpv` hardware-accelerated Wayland playback + `porthole-tv` backend).

## Screenshots

### Internet TV — DroneTV Scenic Aerials
![DroneTV Scenic Aerials on porthole-tv](assets/drone-tv.png)

### Live OTA Broadcast TV — MeTV Toons (44.7)
![MeTV Toons OTA broadcast on porthole-tv](assets/metv-toons.png)

![MeTV Toons OTA broadcast with live closed captions on porthole-tv](assets/metv-toons-2.png)
