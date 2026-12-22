# Pages: show it instead of describing it

Use a page for a plan with several steps, a report with numbers, options side by side, a diagram or a design. Keep a short
answer in the chat. If the person or the project wants a Markdown file, write that too.

## Make the link

`pb preview` serves a port, not a file, so a small web server hands out the page.

1. Make a new, empty folder outside the project, and write the page there as `index.html`. Never serve the project folder
   or your home folder: they can hold keys and `.env` files.

2. Start a web server for only that folder, in the background, so that it runs on after your command ends:

   ```sh
   nohup python3 -m http.server 8765 --bind 127.0.0.1 --directory /tmp/plan-page > /dev/null 2>&1 &
   ```

   Take another port if this one is in use. On Windows the program is `py`. Without Python, any static web server will do.

3. Check that it answers, then make the link:

   ```sh
   curl -sI http://127.0.0.1:8765/
   pb preview 8765 --private --ttl 8h --background --json
   ```

4. Give the person the link with a summary of two or three lines, so that they can also answer without opening it:

   > The plan is here: <link>. Only you can open it, signed in to Paperboat, also on your phone. It ends in 8 hours.

To change the page, write the same file again; the link stays. When the work is done, stop the preview and the web server
and delete the folder.

## The page

- One file: CSS and SVG inside it, no scripts or fonts from elsewhere.
- Readable on a phone: `<meta name="viewport" content="width=device-width, initial-scale=1">`, one column, text of at least
  16px, wide tables in a box that scrolls sideways.
- Light and dark: `color-scheme: light dark`.
- The decision or result first, then the steps, then the details. Say what you need from the person.
- No secrets, keys or ENV values, and no text from a machine without escaping it as HTML.
