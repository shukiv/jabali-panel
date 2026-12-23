// The stored argv shown back as one line. Quoted only so it reads like the
// command that was typed; an unchanged command is never sent again.
const shellQuote = (a: string): string =>
  /^[A-Za-z0-9_@%+=:,./-]+$/.test(a) ? a : `'${a.replace(/'/g, `'\\''`)}'`;
export const argvToCommand = (argv: string[]): string => argv.map(shellQuote).join(" ");
