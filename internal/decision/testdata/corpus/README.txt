Release-name corpus shared by internal/decision (quality facts) and internal/hunt (identity facts).

Every line is one realistic scene / P2P / Usenet / fansub style release name followed by the facts
a correct parser must extract. Group tags are invented unless the parser has to recognise a
specific one.

  <release name> ## key=value; key=value; ...

Identity keys (checked through scanner.ParseFilename exactly the way hunt.MatchIdentity calls it):
  k     m (movie) | e (episode / pack) | ? (identity not asserted: hashes, batches, extras)
  t     title (compared case-, punctuation- and diacritic-insensitively)
  y     year                      s / e   season / episode       ee  last episode of a range
  se    last season of a range    pack    1 = season / series pack
  abs   anime absolute number     date    air date YYYY-MM-DD

Quality keys (checked through decision.Parse); anything omitted must come back as the default:
  r     resolution (unknown)      src     source (unknown)       c   codec (unknown)
  hdr   comma list ()             a       audio comma list ()    ed  edition (Standard)
  f     flags comma list ()       g       release group ()       svc streaming service ()
  ec    episode count of a multi-episode release (0)

Markers:
  xq=field,field   quality fields decision.Parse does not read correctly yet; remove the marker
                   when fixed (the quality test fails until it is removed)
  xi=field,field   identity fields scanner.ParseFilename does not read correctly yet; remove the
                   marker when fixed (the identity test logs a note until it is removed)
Lines starting with # are comments.
