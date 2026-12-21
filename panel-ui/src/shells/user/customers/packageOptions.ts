import type { TFunction } from "i18next";

import type { CustomerPackage } from "../../../hooks/useResellerCustomers";

// The package picker's two groups; a group with nothing in it is left out.
export function packageOptionGroups(
  allowed: CustomerPackage[],
  own: CustomerPackage[],
  label: (pkg: CustomerPackage) => string,
  t: TFunction,
) {
  const group = (title: string, packages: CustomerPackage[]) => ({
    label: title,
    options: packages.map((pkg) => ({ value: pkg.id, label: label(pkg) })),
  });
  return [
    group(t("customers.packages.group_allowed"), allowed),
    group(t("customers.packages.group_mine"), own),
  ].filter((item) => item.options.length > 0);
}
