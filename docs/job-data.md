# Stored job data

How the app cleans up LLM results, tracks whether a posting is still listed and turns the
free-text salary into structured fields.

## Normalisation of LLM results

Independently of the model, every result is cleaned up
right after parsing, so answers of older prompts or other models profit as well:

- Skills become single canonical names from a small taxonomy
  (`internal/parser/taxonomy.go`): `golang` → `Go`, `k8s` → `Kubernetes`, `Java 17` → `Java`,
  `.net core` → `.NET`, `postgres` → `PostgreSQL`. Entries are always split at `,` `;` `|`;
  filler such as "experience with", "Kenntnisse in" or "mindestens 3 Jahre" is cut off;
  "or", "and" and `/` split only when every part is a known skill (`Ruby or Golang or C++` →
  `Ruby`, `Go`, `C++`; `SWIFT/SEPA` and `UI/UX` stay whole). Short names stay as written
  (`Abacus ERP`, `Azure DevOps`); sentences are reduced to the known skills they name.
- Spoken languages move from the skill lists to `languages`, which holds English names only
  (`German C1`, `Stilsicheres Deutsch in Wort und Schrift` → `German`).
- Duplicates are removed case-insensitively; a must-have skill is not repeated as optional.
- `employmentType` becomes `full-time`, `part-time`, `contract`, `internship` (also
  apprenticeships) or `temporary`; a workload range counts by its upper bound (`80-100%` →
  `full-time`). Unrecognised text is kept.
- The new field `workModel` is `onsite`, `hybrid` or `remote`. `remote` keeps its meaning
  "remote work possible" (true for `hybrid` and `remote`), so existing statistics stay
  comparable.
- Empty lists are stored as `[]`, never `null`.
- The structured salary: `salaryMin`, `salaryMax` (gross per year at 100 %, missing = bound
  unknown), `salaryCurrency` (`CHF`, `EUR`, `USD`, `GBP`; missing if not recognisable),
  `salaryPeriod` (`year`, `month`, `day`, `hour`: how the posting stated it) and
  `salarySource`. The free text `salary` stays. Precedence: structured portal fields
  (`source`; the JobCloud detail data has none today), then the amounts the LLM read
  (`llm`: `salaryAmountMin/Max`, `salaryCurrency`, `salaryPeriod` in the schema, only when
  the posting states the number), then the deterministic parser on the `salary` text
  (`parsed`, `internal/parser/salary.go`). See [Structured salary](#structured-salary).

Jobs stored before this change are not rewritten. The skill endpoints
(`/stats/mustskills/{skill}` etc.) accept synonyms and also find older jobs stored under one
(`golang` finds `Go` and `golang`).

## Listing lifecycle (firstSeen, lastSeen)

Every job records when a scrape run first and last found it among its search hits:
`firstSeen` and `lastSeen` (UTC), the search page of that last sighting (`lastSeenPage`,
1 = first page) and `source`, the scraper key. A run sets them for a new job, and for
every hit already stored it only moves `lastSeen` and `lastSeenPage` on, with one bulk
update per search page: no detail request and no LLM call. Trends by `firstSeen`
(`/stats/new-postings-per-day`) do not depend on the posting date the LLM reads from the
ad.

**What "delisted" means, and what it cannot mean.** A run only sees the search pages it
scrapes: `default_pages` × `page_size` hits of `query`, newest first (100 by default).
A job that is still online but has slid beyond these pages is not seen any more either.
Not being seen therefore proves little on its own; the page of the last sighting says
more. Each job not found for `listing_stale_after` (default `7d`) falls in one of two
sets:

- **delisted** (`/jobs?active=false`): last seen on a page well inside the window,
  `lastSeenPage <= default_pages − 1 − listing_safe_page_margin` (pages 1..3 with the
  defaults 5 and 1). It disappeared while newer jobs still came after it, so it was most
  likely taken offline.
- **uncertain** (`/jobs?active=uncertain`): last seen on the last pages of the window, on
  an unknown page (jobs saved before `lastSeenPage` existed) or by a scraper without
  config. It may just have slid beyond the scraped pages.

Jobs seen within `listing_stale_after` are listed (`active=true`). Jobs without
`lastSeen` (old jobs never found again since `backfill-seen`) are in none of the sets,
unless `verify-listings` recorded them as delisted (see below).
`/stats/active-jobs` counts the jobs of each set (and the remaining jobs without
`lastSeen` as `unknown`) with the same filters as `/jobs?active=`.
The states are derived at query time, so a job that shows up again is listed again and a
changed setting applies at once. `isActive` stays what the LLM read from the ad. This
remains a heuristic: a job that drops off the portal's ranking (not only by age) or a
portal that reorders results can still be misclassified. Scraping more pages (up to
`max_pages`) widens the window and the share of safe pages.

**Verified delistings.** `job-scraper verify-listings` settles the uncertain and unknown
jobs by asking the portal once for each detail URL (see [verify-listings](maintenance.md#verify-listings)).
The only new stored field is `delistedAt`: a job with it counts as delisted
(`active=false`, also without `lastSeen`) whatever its `lastSeen`, unless `lastSeen` is
later (seen again after the check); a scrape run that finds the job again removes
`delistedAt`. A job the portal still serves gets `lastSeen` = time of the check (and no
`lastSeenPage`), so it is listed for `listing_stale_after` and then uncertain again until
a run or the next check finds it. "delisted" therefore means safely delisted (by the
search pages) or verified as delisted (by the portal).

`listing_stale_after` trades accuracy for robustness: shorter marks jobs as gone sooner,
but a few failed or paused runs (every 6 h by default) then delist jobs that are still
online. `7d` survives a lost weekend of runs.

`/stats/listing-duration` takes only delisted jobs last seen within `window`
(default `180d`) into its percentiles, so its numbers lag by `listing_stale_after`. The
duration ends at `lastSeen` also for verified jobs: `delistedAt` of a 404 is the time of
the check, not when the job went offline. It only counts:

- `uncertain` jobs (see above; verified ones are not uncertain);
- `seenOnce`: `lastSeen = firstSeen`, found by a single run, duration unknown;
- `leftCensored`: the ad's `postingDate` lies more than two days before `firstSeen`, so
  the job was online before the runs first saw it (e.g. jobs found when scraping started)
  and `lastSeen - firstSeen` would understate its duration.

## Structured salary

`salary` is free text ("120000-160000 CHF", "CHF 8'500 pro Monat x13", "nach Vereinbarung").
The structured fields make it comparable; `/stats/salary-bands` and
`/stats/salary-coverage` use them. Rules of the conversion (`parser.AnnualSalary`, also
applied to the LLM's amounts):

- gross per year at 100 %: month ×12, ×13 if a 13th monthly salary is stated (in the
  salary text or the benefits: "13. Monatslohn", "x13", "13th month salary"); day ×260;
  hour ×2080 (40 h × 52 weeks, paid holidays included). Without a stated period, amounts
  from 20'000 count as yearly, amounts from 1'000 below that as monthly, and a factor
  ("x13", "13 x") makes them monthly;
- a bound outside 20'000..500'000 per year drops the whole salary (a workload, a salary
  class or a mis-stated period, not a salary); a net salary ("netto", "Nettolohn", "net")
  yields no structured salary, also from the LLM: the fields are gross only;
- currencies are never converted; the parser recognises CHF (also Fr., Franken and the
  Swiss separator `'`), EUR, USD and GBP, otherwise the currency stays unknown. The salary
  bands use CHF only;
- the parser reads one amount or a range (`-`, `–`, `bis`, `to`, `à`), `k`, separators
  `'`, `’`, `,`, `.` and space, and open ranges ("ab", "from" → only `salaryMin`; "bis
  zu", "up to" → only `salaryMax`). Several amounts without a range, several periods or
  currencies are ambiguous and yield nothing: it never guesses. A bare number without
  currency, period, separator or `k` ("8001 Zürich", "ID 12345") and an amount after a
  bonus word ("Bonus bis CHF 20'000", "Prämie", "variable") are no salary;
- the LLM's amounts count only if every stated bound is written in the posting (the LLM
  input) or the `salary` text, and, if the parser reads the `salary` text, only if they
  agree with it within 10 %; otherwise the parsed value wins.

The salary bands use the midpoint `(salaryMin + salaryMax) / 2` of ranges stated per year
or month with both bounds: hourly and daily rates (often contractors) and open ranges are
left out (`salary-coverage` counts the rates). They show percentiles only for groups of
at least 5 jobs (`minGroupSize`) of at least 3 different companies (`minCompanies`), also
with filters.
