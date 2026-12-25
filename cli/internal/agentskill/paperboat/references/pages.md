# Pages: show it instead of describing it

Use a page for a plan with several steps, a report with numbers, options side by side, a diagram or a design. Keep a short
answer in the chat. If the person or the project wants a Markdown file, write that instead.

## Make the link

A finished page, file or folder goes out with `pb share`. It needs no web server:

1. Make a new folder and write the page there as `index.html`. Share only what you made for the person, never the project
   folder or your home folder: they can hold keys and `.env` files.

   ```sh
   mktemp -d
   ```

2. Make the link to the page. `pb share` copies it into this computer's Inbox and serves the copy:

   ```sh
   pb share /tmp/tmp.a1b2c3/index.html --private --ttl 8h --json
   ```

   A folder opens as a page that lists its files, so put everything the page needs into the one file. `--on <machine>` lets
   another machine of the person serve it, also while this one is off.

3. Give the person the link with a summary of two or three lines, so that they can also answer without opening it:

   > The plan is here: <link>. Only you can open it, signed in to Paperboat, also on your phone. It ends in 8 hours.

The link keeps the page as it was shared. To change it, write the file again, share it again and give the new link; stop
the old one with `pb tunnel delete <id>` (`tunnel_id` in the answer). Delete your folder when you finish.

## Only for a page that needs scripts

`pb share` shows a finished page. A page that runs scripts or loads other files beside it needs a web server and
`pb tunnel`:

1. Start a web server for only the page's folder, detached as here and not as a task of your session, so that it runs on
   when you finish. Put in the folder and a free port:

   ```sh
   nohup python3 -m http.server 8765 --bind 127.0.0.1 --directory /tmp/tmp.a1b2c3 > /dev/null 2>&1 &
   ```

   On Windows, in PowerShell:

   ```powershell
   Start-Process -WindowStyle Hidden py -ArgumentList '-m http.server 8765 --bind 127.0.0.1 --directory C:\plan-page'
   ```

   Without Python, any static web server for that one folder will do.

2. Check that the answer is your page, not another server on that port. Then make the link:

   ```sh
   curl -s http://127.0.0.1:8765/
   pb tunnel 8765 --private --ttl 8h --background --json
   ```

To change the page, write the same file again; the link stays. Leave it running when you finish. When the person is done,
stop the temporary tunnel and the web server and delete the folder.

## The page

- One file: CSS and SVG inside it, no scripts or fonts from elsewhere.
- Readable on a phone: `<meta name="viewport" content="width=device-width, initial-scale=1">`, one column, text of at least
  16px, wide tables in a box that scrolls sideways.
- Light and dark: `color-scheme: light dark`.
- The decision or result first, then the steps, then the details. Say what you need from the person.
- No secrets, keys or ENV values, and no text from a machine without escaping it as HTML.
