# Phone access

See who is live and start or stop recording from a phone on the same network as your PC. It is off until you turn it on.

## Set it up

1. On the PC, open **Settings → Integrations** and turn on **Phone access**.
2. If Windows Firewall asks, allow the app on **private** networks.
3. Scan the QR code with your phone's camera. The page opens in your browser, already paired.
4. To keep it handy, use your browser's **Add to Home Screen**.

Without a camera, type the address shown under the switch into your phone's browser and enter the 6-digit code.

## What the phone can do

List your tracked creators with their live status, and start or stop a recording. Adding creators, settings, cookies, keys and recorded files stay on the PC.

The PC has to be on and awake, with the app running (the tray is enough).

## Security

- Only local network addresses are answered. The desktop interface still listens on `127.0.0.1` only.
- Five wrong codes lock pairing until you turn the switch off and on.
- Turning **Phone access** off closes the port and signs every phone out.
- The connection is **not encrypted**. Anyone who can intercept traffic on your network could copy a phone's sign-in and start or stop recordings. Turn it on only on a network you trust.

## If the phone can't connect

- Check that both are on the same network. Guest Wi-Fi often blocks devices from seeing each other.
- In Windows, set the network to **Private**, or allow the app under **Windows Security → Firewall & network protection → Allow an app through firewall**.
- With a VPN on, the QR code may carry the VPN's address. Try the other address listed under it, or turn the VPN off.
- If your router gave the PC a new address, scan the QR code again.
- The app uses port `47800`. If another program holds it, the switch stays off and says so.
