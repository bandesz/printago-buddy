# User flows

## Flow 1: Switch off, same pairs on both pages

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. Two pending jobs can run on both. The older job's only difference from Beta is a `build_plate_*` tag. Alpha's tags include that plate token. Beta's do not. Neither job is prioritized. The low-priority queue is on.
**Steps:**
1. Open `/queue` → the older job's assignment cell is `1 · Alpha`. The younger job's assignment cell is `2 · Beta`. `#assignment-order-{olderJobID}` reads `1`. `#assignment-order-{youngerJobID}` reads `2`. The best-matching printers column is present.
2. Open `/printers` → Alpha shows the older job and `#assignment-order-Alpha` reads `1` at the top right of that thumbnail. Beta shows the younger job and `#assignment-order-Beta` reads `2`.
3. A printer with no assigned row shows no `#assignment-order-…` and no next job.
**Error paths:**
- The scheduler pass fails before any plan has been published → both pages show `plan.Err`. The queue assignment cells stay `Calculating…`. Printer cards show no next job and no number.
- A later pass fails → both pages show `plan.Err`. The numbers and pairs from the last published plan stay.

## Flow 2: Switch on

**Actor:** operator
**Precondition:** Smart queue is on. The jobs and printers are the ones in Flow 1. Alpha is not ready. Beta is ready.
**Steps:**
1. After the reservation pass finishes, `/queue` and `/printers` show the Flow 1 pairs and the same numbers.
2. Buddy pins `printer.id` of the older job to Alpha and of the younger job to Beta.
3. Beta can start the younger job while Beta's plate tag still names the previous plate. Alpha does not start the older job until Alpha is marked ready.
**Error paths:**
- A reservation write fails → the previous published pairs stay on both pages, `plan.Err` is shown, and this pass does not publish the new pairs.

## Flow 3: Number 1 is the prioritized job

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. Two jobs can run on both. The younger job is prioritized. The older job is not. Neither plate token prefers one printer.
**Steps:**
1. Open `/queue` and `/printers` → the prioritized job is `1` on one printer. The older job is `2` on the other printer. The same printer gets the same number on both pages.
**Error paths:**
- One idle printer can run both jobs → the prioritized job is `1` on that printer. The older job's cell is `Waiting for a printer` and has no `#assignment-order-…`. The other printer, if it exists and was not assigned, has no number.

## Flow 4: Nothing to number

**Actor:** operator
**Precondition:** Smart queue is off.
**Steps:**
1. A job that fails material matching on every printer → the assignment cell is `No compatible printer` and has no `#assignment-order-…`. Idle printers show no next job.
2. The low-priority queue is off and a priority-1000 job matches an idle printer → the cell is `Waiting for a printer` and has no number. That printer does not show the job.
3. A merged-plate child → the cell is `Part of a merged plate` and has no number.
4. A job whose `createdAt` cannot be parsed → the cell is `Unreadable job age` and has no number.

## Flow 5: Equal printers

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. One pending job can run on both. Alpha's tags include the job's `build_plate_*` token. Beta's do not.
**Steps:**
1. Open `/queue` → the assignment cell is `1 · Alpha`.
2. Open `/printers` → Alpha shows that job and `#assignment-order-Alpha` reads `1`. Beta shows no next job and has no number.

## Flow 6: The plate does not take the only printer

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. The older job can run on both, and Alpha has its plate token. The younger job can run only on Alpha.
**Steps:**
1. Open `/queue` and `/printers` → the younger job is on Alpha. The older job is on Beta. The older job's number is `1`. The younger job's number is `2`.

## Flow 7: Each job keeps its own plate

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. Both jobs can run on both printers. Alpha has the older job's plate token and not the younger job's. Beta has the younger job's plate token and not the older job's. Neither job is prioritized.
**Steps:**
1. Open `/queue` and `/printers` → the older job is `1` on Alpha. The younger job is `2` on Beta.

## Flow 8: The earlier job gets the shared plate printer

**Actor:** operator
**Precondition:** Smart queue is off. Alpha and Beta are idle and online. Both jobs can run on both printers and name the same plate token. Alpha has that token. Beta does not. Neither job is prioritized. The older job's `createdAt` is earlier.
**Steps:**
1. Open `/queue` and `/printers` → the older job is `1` on Alpha. The younger job is `2` on Beta.
