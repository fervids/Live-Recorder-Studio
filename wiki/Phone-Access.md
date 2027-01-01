# Phone access

Use Live Recorder Studio from a phone on the same network as your PC. It is the desktop app laid out for a small screen. It is off until you turn it on.

## Set it up

1. On the PC, open **Settings → Integrations** and turn on **Phone access**.
2. If Windows Firewall asks, allow the app on **private** networks.
3. Scan the QR code with your phone's camera. The page opens in your browser, already paired.
4. To keep it handy, use your browser's **Add to Home Screen**.

Without a camera, type the address shown under the switch into your phone's browser and enter the 6-digit code.

## What you can do from the phone

Everything in the app: watch live previews and chat, start and stop recording, manage creators, play, trim, download and delete recordings, manage cookie profiles, read stats and activity, change settings and install updates. A bar at the bottom switches between sections; **More** opens the rest.

These stay on the PC:

- The FFmpeg path, network (`\\server`) output folders and the folder picker.
- Saved cookie values, and the saved Euler key, proxy and webhook address. The phone shows them as dots and can replace or remove them.
- The Phone access switch and pairing code.
- Logging in for the cookie helper: its window opens on the PC.
- Browser pop-up notifications. PC and webhook notifications still work.

While you watch a live, its chat runs over the video; the speech-bubble button hides it. **+** at the top adds a creator.

Multiview on a phone plays up to four feeds at once. Live preview on an iPhone needs iOS 17.1 or newer.

The PC has to be on and awake, with the app running (the tray is enough).

## Security

- Only local network addresses are answered. The desktop interface still listens on `127.0.0.1` only.
- Five wrong codes lock pairing until you turn the switch off and on.
- Turning **Phone access** off closes the port and signs every phone out.
- The connection is **not encrypted**. Anyone who can intercept traffic on your network could copy a phone's sign-in and do what the phone can, including deleting recordings and installing updates. Turn it on only on a network you trust.

## If the phone can't connect

- Check that both are on the same network. Guest Wi-Fi often blocks devices from seeing each other.
- In Windows, set the network to **Private**, or allow the app under **Windows Security → Firewall & network protection → Allow an app through firewall**.
- With a VPN on, the QR code may carry the VPN's address. Try the other address listed under it, or turn the VPN off.
- If your router gave the PC a new address, scan the QR code again.
- The app uses port `47800`. If another program holds it, the switch stays off and says so.
