# 0009: Lexicon publication

Status: waiting for the owner of `atmail.network`. Date: 2026-12-01.

## 1 Requirement

An atproto OAuth server grants a `space:` scope only when it can resolve the
space type's Lexicon. `atmaild` requests scopes on `network.atmail.mailbox` and
`network.atmail.store` ([0008](0008-m4-plan.md) §4.2). Without published
Lexicons, every sign-in fails with `invalid_scope`: "Unable to retrieve space
declarations".

Resolution, as the PDS does it:

1. Read the DNS TXT record at `_lexicon.atmail.network`. Its value is
   `did=<DID>`.
2. Resolve the DID to its PDS.
3. Read the record `com.atproto.lexicon.schema/<NSID>` from that DID's repo.
4. Check that `defs.main.type` is `space`.

`_lexicon.atmail.network` has no TXT record on 2026-12-01.

## 2 Steps for the domain owner

1. Create an atproto account to hold the Lexicons. Use it for nothing else.
2. Build `atmaild` from this repo and publish:

   ```sh
   ATMAIL_PASSWORD='<app password>' \
     atmaild lexicons publish -pds https://<pds host> -identifier <handle or DID>
   ```

   It writes one `com.atproto.lexicon.schema` record per Lexicon in
   `lexicons/network/atmail`, then prints the DNS record.
3. Add the DNS record it prints:

   ```text
   _lexicon.atmail.network.  TXT  "did=<DID of the account>"
   ```

4. Check the result:

   ```sh
   atmaild lexicons check
   ```

   It resolves the TXT record and compares each published record with the
   Lexicons in the build. It exits 0 when all match.
5. Run `publish` again after every Lexicon change, then `check`.

## 3 Test networks

The e2e PDSes set `PDS_LEXICON_AUTHORITY_DID` to an account that the suite
fills with the Atmail Lexicons (`e2e/src/lexicons.ts`). That setting sends
every Lexicon lookup on the PDS to one account, so it is for test networks
only.
