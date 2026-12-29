# Jay's cases

37 browser jobs on 34 made-up websites in German, French and English. Jay works with its real instructions and tools in a real Chromium and the real browser service. A proxy answers for every address, so no page can reach the internet. Rules play the owner. What the websites recorded decides whether a job succeeded.

1. Install the dependencies of `browser/service` and a Playwright Chromium. Node 26 or later is needed.
2. Start the browsers. Two to four fit on a laptop.

   ```sh
   JAY_CHROMIUM=/path/to/chromium node evals/jay/lab.mjs 4 /tmp/jay-lab
   ```

3. In another shell, name the file that it wrote.

   ```sh
   export WADDLEBY_JAY_LAB=/tmp/jay-lab/slots.json
   go run ./cmd/waddleby eval models try --role jay --model NAME --levels low,medium,high --price 40,2,200 --dir ~/model-try
   ```

## Play all cases without a model

This plays the scripted answer of every case in the browsers. It uses no account. With two slots it takes a few minutes. Start the browsers first and run it from the root of the checkout.

```sh
export WADDLEBY_JAY_LAB=/tmp/jay-lab/slots.json
dir=$(mktemp -d)
ln -s "$PWD/evals/models/sets" "$PWD/evals/models/frozen" "$dir"
echo '{"parallel": 2, "parallelPerSetting": 2, "connectionsPerMinute": 50, "turns": 1, "credits": 1}' > "$dir/settings.json"
for stage in 0 1 2 3; do go run ./cmd/waddleby eval models freeze --dir "$dir" --role jay --stage $stage; done
```

`stage 0 is already frozen` means that every case of the stage passed. A failure names the case. `--fake` leaves Jay out, because invented answers cannot use a browser.

[RULES.md](RULES.md) has the rules that were fixed before the first run, [CHANGES.md](CHANGES.md) every later correction, and [RESULTS.md](RESULTS.md) the result of December 2026.
