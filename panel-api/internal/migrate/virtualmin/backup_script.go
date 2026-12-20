package virtualmin

import (
	"fmt"
	"strings"
	"time"
)

func renderBackupScript(p *backupPlan) string {
	vars := map[string]string{}
	var declarations []string
	set := func(value string) string {
		if v, ok := vars[value]; ok {
			return v
		}
		v := fmt.Sprintf("V%d", len(vars))
		vars[value] = v
		declarations = append(declarations, fmt.Sprintf("%s=%s", v, shellSingleQuote(value)))
		return v
	}
	var body strings.Builder
	user := set(p.user)
	primary := set(p.primary)
	for _, d := range p.domains {
		set(d.name)
		set(d.docroot)
		set(d.cert)
		set(d.key)
		set(d.ca)
	}
	set(p.contact)
	set(p.dbUser)
	for _, db := range p.dbs {
		set(db)
	}
	for _, m := range p.mail {
		set(m.address)
		set(m.path)
	}
	for _, sh := range p.shadows {
		set(sh.domain)
		set(sh.local)
		set(sh.unix)
		set(sh.address)
	}
	for _, a := range p.aliases {
		set(a.name)
		set(a.real)
	}
	for _, f := range p.forwarders {
		set(f.domain)
		set(f.address)
		for _, target := range f.targets {
			set(target)
		}
	}
	for _, n := range p.notes {
		set(n.code)
		set(n.detail)
	}
	for _, d := range p.domains {
		if d.cert != "" {
			set(d.cert)
		}
		if d.key != "" {
			set(d.key)
		}
		if d.ca != "" {
			set(d.ca)
		}
	}
	// Assign every collected value once at the top of main.
	fmt.Fprintf(&body, "U=\"$%s\"; PRIMARY=\"$%s\"\n", user, primary)
	fmt.Fprintf(&body, "ROOT=\"$TMP/cpmove-$U\"\nmkdir -p \"$ROOT/cp\" \"$ROOT/mysql\" \"$ROOT/dnszones\" \"$ROOT/apache_tls\" \"$ROOT/mail-shadow\" \"$ROOT/va\" \"$ROOT/cron\"\n")
	fmt.Fprintf(&body, "printf 'USER=%%s\\nDNS=%%s\\nCONTACTEMAIL=%%s\\n' \"$%s\" \"$%s\" \"$%s\" > \"$ROOT/cp/$U\"\n", user, primary, set(p.contact))
	body.WriteString("P=/etc/shadow; if [ -f \"$P\" ] && [ ! -L \"$P\" ]; then h=$(head -c 16777216 -- \"$P\" | awk -F: -v u=\"$U\" '$1==u {print $2; exit}'); if [ -n \"$h\" ]; then printf '%s\\n' \"$h\" > \"$ROOT/shadow\"; fi; fi\n")
	for _, d := range p.domains {
		dv := set(d.name)
		if d.docroot != "" {
			fmt.Fprintf(&body, "printf '%%s\\t%%s\\n' \"$%s\" \"$%s\" >> \"$ROOT/domains-paths.txt\"\n", dv, set(d.docroot))
		}
		fmt.Fprintf(&body, "P='/var/lib/bind/'\"$%s\"'.hosts'; if [ -f \"$P\" ] && [ ! -L \"$P\" ]; then head -c 4194304 -- \"$P\" > \"$ROOT/dnszones/\"\"$%s\".db; else : > \"$ROOT/dnszones/\"\"$%s\".db; printf 'zone_missing\\t%%s\\n' \"$%s\" >> \"$ROOT/notes.txt\"; fi\n", dv, dv, dv, dv)
		if d.cert != "" {
			caVar := ""
			if d.ca != "" {
				caVar = set(d.ca)
			}
			body.WriteString(renderSSL(dv, set(d.cert), set(d.key), caVar,
				strings.HasPrefix(d.cert, "/etc/ssl/virtualmin/"),
				strings.HasPrefix(d.key, "/etc/ssl/virtualmin/"),
				d.ca != "" && strings.HasPrefix(d.ca, "/etc/ssl/virtualmin/"),
				"/etc/ssl/virtualmin", "0"))
		}
	}
	for _, m := range p.mail {
		fmt.Fprintf(&body, "printf '%%s\\t%%s\\n' \"$%s\" \"$%s\" >> \"$ROOT/mail-paths.txt\"\n", set(m.address), set(m.path))
	}
	for _, sh := range p.shadows {
		dv := set(sh.domain)
		uv := set(sh.unix)
		lv := set(sh.local)
		av := set(sh.address)
		fmt.Fprintf(&body, "pw=$(getent passwd \"$%s\" || true); if [ -n \"$pw\" ]; then uid=$(printf '%%s\\n' \"$pw\" | cut -d: -f3); home=$(printf '%%s\\n' \"$pw\" | cut -d: -f6); case \"$home\" in /home/$U/*) if [ \"$uid\" -ge 1000 ] 2>/dev/null; then P=/etc/shadow; if [ -f \"$P\" ] && [ ! -L \"$P\" ]; then h=$(head -c 16777216 -- \"$P\" | awk -F: -v u=\"$%s\" '$1==u {print $2; exit}'); else h=; fi; if [ -n \"$h\" ]; then mkdir -p \"$ROOT/mail-shadow/\"\"$%s\"; printf '%%s:%%s\\n' \"$%s\" \"$h\" >> \"$ROOT/mail-shadow/\"\"$%s\"/shadow; fi; else printf 'mailbox_hash_skipped\\t%%s\\n' \"$%s\" >> \"$ROOT/notes.txt\"; fi;; *) printf 'mailbox_hash_skipped\\t%%s\\n' \"$%s\" >> \"$ROOT/notes.txt\";; esac; else printf 'mailbox_hash_skipped\\t%%s\\n' \"$%s\" >> \"$ROOT/notes.txt\"; fi\n", uv, uv, dv, lv, dv, av, av, av)
	}
	for _, a := range p.aliases {
		fmt.Fprintf(&body, "printf '%%s\\t%%s\\n' \"$%s\" \"$%s\" >> \"$ROOT/aliases.txt\"\n", set(a.name), set(a.real))
	}
	for _, f := range p.forwarders {
		var ts []string
		for _, t := range f.targets {
			ts = append(ts, "$"+set(t))
		}
		fmt.Fprintf(&body, "printf '%%s: %%s\\n' \"$%s\" \"%s\" >> \"$ROOT/va/\"\"$%s\"\n", set(f.address), strings.Join(ts, ", "), set(f.domain))
	}
	for _, n := range p.notes {
		fmt.Fprintf(&body, "printf '%%s\\t%%s\\n' \"$%s\" \"$%s\" >> \"$ROOT/notes.txt\"\n", set(n.code), set(n.detail))
	}
	// Home reads are constrained to the validated account home and run as its owner.
	if p.homeOK {
		body.WriteString("P=\"/home/$U/.ssh/authorized_keys\"; if [ -f \"$P\" ] && [ ! -L \"$P\" ]; then mkdir -p \"$ROOT/homedir/.ssh\"; timeout 30 runuser -u \"$U\" -- head -c 262144 -- \"$P\" > \"$ROOT/homedir/.ssh/authorized_keys\" || rm -f \"$ROOT/homedir/.ssh/authorized_keys\"; [ -s \"$ROOT/homedir/.ssh/authorized_keys\" ] || rm -f \"$ROOT/homedir/.ssh/authorized_keys\"; rmdir \"$ROOT/homedir/.ssh\" 2>/dev/null || true; fi\n")
	}
	body.WriteString("if crontab -l -u \"$U\" > \"$ROOT/cron/$U\" 2>/dev/null; then :; else rm -f \"$ROOT/cron/$U\"; fi\n")
	if len(p.dbs) > 0 {
		body.WriteString("mysql -BN -e 'SELECT 1' >/dev/null 2>&1 || exit 21\n")
		for _, db := range p.dbs {
			dv := set(db)
			fmt.Fprintf(&body, "mysqldump --single-transaction --skip-lock-tables \"$%s\" > \"$ROOT/mysql/vmin_\"\"$%s\".sql || exit 22\n", dv, dv)
		}
	}
	if p.dbUser != "" {
		dbuv := set(p.dbUser)
		body.WriteString("hash=$(mysql -BN --raw -e \"SELECT authentication_string FROM mysql.user WHERE User='$" + dbuv + "' AND Host='localhost' AND plugin IN ('mysql_native_password','')\" 2>/dev/null | head -n 1); case \"$hash\" in \\*[!0-9A-F]*) hash=;; esac; if printf '%s' \"$hash\" | grep -Eq '^\\*[0-9A-F]{40}$'; then grants=$(mysql -BN --raw -e \"SELECT Db FROM mysql.db WHERE User='$" + dbuv + "' AND Host='localhost'\" 2>/dev/null | sed 's/\\\\_/_/g'); { printf \"GRANT USAGE ON *.* TO '%s'@'localhost' IDENTIFIED BY PASSWORD '%s';\\n\" \"$" + dbuv + "\" \"$hash\"; ")
		for _, db := range p.dbs {
			dbv := set(db)
			fmt.Fprintf(&body, "if printf '%%s\\n' \"$grants\" | grep -Fxq \"$%s\"; then printf \"GRANT ALL PRIVILEGES ON \\`vmin_%%s\\`.* TO '%%s'@'localhost';\\n\" \"$%s\" \"$%s\"; fi; ", dbv, dbv, dbuv)
		}
		body.WriteString("} > \"$ROOT/mysql.sql\"; else printf 'db_user_hash_unavailable\\t%s\\n' \"$" + dbuv + "\" >> \"$ROOT/notes.txt\"; fi\n")
	}
	body.WriteString("tar -czf \"$OUT\" -C \"$TMP\" \"cpmove-$U\"\necho \"$OUT\"\n")
	header := "main() {\nset -e\nexport LC_ALL=C\numask 077\nTMP=\"\"; OUT=\"\"\ncleanup() { rc=$?; if [ -n \"$TMP\" ]; then rm -rf \"$TMP\"; fi; if [ \"$rc\" -ne 0 ] && [ -n \"$OUT\" ]; then rm -f \"$OUT\"; fi; }\ntrap cleanup EXIT\ntrap 'exit 129' HUP INT TERM\nTMP=$(mktemp -d /tmp/jabali-migrate-virtualmin-XXXXXXXXXX)\nOUT=$(mktemp /tmp/cpmove-XXXXXXXXXX)\n"
	return header + strings.Join(declarations, "\n") + "\n" + body.String() + "}\nmain </dev/null\n"
}

func renderSSL(domainVar, certPathVar, keyPathVar, caPathVar string, certRootRead, keyRootRead, caRootRead bool, base, trustedUID string) string {
	reader := func(pathVar, dest string, rootRead bool) string {
		ownerCmd := "timeout 30 runuser -u \"$U\" -- head -c 1048576 -- \"$P\""
		read := ownerCmd + " > \"$TLS/" + dest + "\" || rm -f \"$TLS/" + dest + "\""
		if !rootRead {
			return fmt.Sprintf("P=\"$%s\"; if [ -f \"$P\" ] && [ ! -L \"$P\" ]; then %s; fi\n", pathVar, read)
		}
		return fmt.Sprintf("P=\"$%s\"; D=\"${P%%/*}\"; BASE=%s; TRUSTED_UID=%s; if [ -f \"$P\" ] && [ ! -L \"$P\" ] && [ ! -L \"$D\" ] && [ ! -L \"$BASE\" ] && [ \"$(stat -c %%u -- \"$BASE\" 2>/dev/null)\" = \"$TRUSTED_UID\" ] && [ \"$(stat -c %%u -- \"$D\" 2>/dev/null)\" = \"$TRUSTED_UID\" ] && bm=$(stat -c %%a -- \"$BASE\" 2>/dev/null) && [ $(( 0$bm & 022 )) -eq 0 ] && dm=$(stat -c %%a -- \"$D\" 2>/dev/null) && [ $(( 0$dm & 022 )) -eq 0 ]; then timeout 30 head -c 1048576 -- \"$P\" > \"$TLS/%s\" || rm -f \"$TLS/%s\"; fi; if [ ! -s \"$TLS/%s\" ] && [ -f \"$P\" ] && [ ! -L \"$P\" ]; then %s; fi\n", pathVar, shellSingleQuote(base), shellSingleQuote(trustedUID), dest, dest, dest, read)
	}
	var b strings.Builder
	b.WriteString("TLS=\"$ROOT/apache_tls/$" + domainVar + "\"\nmkdir -p \"$TLS\"\nrm -f \"$TLS/.cert\" \"$TLS/key\" \"$TLS/combined\" \"$TLS/cabundle\"\n")
	b.WriteString(reader(certPathVar, ".cert", certRootRead))
	b.WriteString(reader(keyPathVar, "key", keyRootRead))
	b.WriteString("if [ -s \"$TLS/.cert\" ] && [ -s \"$TLS/key\" ]; then { cat \"$TLS/.cert\"; echo; cat \"$TLS/key\"; } > \"$TLS/combined\"; rm -f \"$TLS/.cert\"; else rm -rf \"$TLS\"; printf 'ssl_skipped\\t%s\\n' \"$" + domainVar + "\" >> \"$ROOT/notes.txt\"; fi\n")
	if caPathVar != "" {
		b.WriteString("if [ -d \"$TLS\" ]; then\n" + reader(caPathVar, "cabundle", caRootRead) + "fi\n")
	}
	return b.String()
}

const backupScriptTimeout = 60 * time.Minute
