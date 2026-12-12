## --space

`--space` names the space a command works in, by slug or UUID. Omitted, a list or a bulk
operation spans every space of the organization you can see, and a single entity is named as
`<space>/<slug>`, which overrides `--space`. `--space "*"` means the same as omitting it.
`--variant` names the same scope by the variant it holds (`cub help flags variant`).
