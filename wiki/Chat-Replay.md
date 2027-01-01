# Chat replay

Save a live's chat and gifts with the recording, then watch them play back in time with the video. It is optional and off until you set it up.

![A recording playing with its saved chat beside the video](../assets/screenshots/06-chat.png)

## Set it up

The app gets chat from [Euler Stream](https://www.eulerstream.com), a separate service with a free plan. You use your own key.

1. Open **Settings → Integrations** and find **Save live chat and gifts**.
2. Press **Get key**, sign in to Euler Stream and copy your API key.
3. Paste it and press **Verify**. The app only keeps a key that Euler Stream accepts.
4. Press **Choose creators**. The **Accounts** page now has a **Chat** switch for each creator. Turn it on for the ones you want.

Now record as usual, by hand or with auto-record.

## Watch it

When a creator with **Chat** on is live, new messages appear in **Live chat** on the **Studio** page while you watch or record them, with a total of the coins gifted since chat connected. The live's like count appears beside **watching** in the preview; likes are not saved with recordings. Watching without recording saves nothing, but it does use your Euler Stream quota.

Play the recording from **Recordings**. If chat was saved, it appears beside the video and follows along when you skip forwards or back. There is no panel if nothing was saved.

Above the timeline, a graph shows how many people were watching. Click it to jump there, or click **Peak** for the busiest moment. **Top gifters** in the chat panel lists who sent the most coins. Recordings made before this was added have no graph.

## Export it

Once a recording has finished, open its ⋯ menu on **Recordings** and press **Export chat**. You get a CSV file that opens in Excel or Google Sheets, with one row per message or gift: the time in the video, the sender, the text, the gift, how many, and the coins. The item only appears on recordings with saved chat.

Text that a spreadsheet would run as a formula starts with an apostrophe.

## Stay within your plan

Euler Stream limits how much each key can use. Once your key is verified, the sidebar shows what you have used today, just above the coloured bars. Click it for details.

- The app connects only while it is recording a creator with **Chat** on, or while you are watching one on the **Studio** page.
- Recording the same live again on the same day doesn't use another live room.
- If you reach a limit, the video keeps recording. Chat pauses for an hour before the app tries again.

## Good to know

- **Only new recordings have chat.** It can't be added to lives you already recorded.
- **Trimmed clips don't include it.** The chat stays with the original recording.
- **It doesn't work with a proxy.** Chat stays off while a proxy is set.
- **It is saved on your PC**, including viewers' names and picture links, in the hidden data folder beside the recording. Deleting the recording in the app deletes its chat too.
- **Profile pictures load from TikTok** as chat is shown. TikTok's links expire, so older replays show initials instead. Pictures are not loaded while a proxy is set.
- **Euler Stream receives** your key and the handles of creators you watch or record with **Chat** on. See [Privacy and telemetry](Privacy-and-Telemetry.md).

## No chat on a recording?

1. Check that **Chat** was on for that creator on the **Accounts** page.
2. Check that **Settings → Integrations** still says **Key verified** and that you have usage left.
3. Look on the **Activity** page. If chat stopped or couldn't be saved, the reason is there.
