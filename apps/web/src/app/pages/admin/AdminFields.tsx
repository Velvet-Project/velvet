import { t } from '@lingui/core/macro';
import { Children, type ReactElement, type ReactNode } from 'react';
import { useSharedMediaQuery } from '../../../hooks/useSharedMediaQuery';

// Keep the identifying cells and actions in the row. Collapse secondary columns
// together, so their labels and values always use the same breakpoint.
export default function AdminFields({
  labels,
  children,
  wide = false,
}: {
  labels: string[];
  children: ReactElement<{ children: ReactNode }>[];
  wide?: boolean;
}) {
  const compact = useSharedMediaQuery(wide ? '(max-width: 1535px)' : '(max-width: 767px)');
  if (!compact) return children;
  if (children[0].type === 'th')
    return (
      <th scope="col" className="px-3 py-2 text-start font-medium text-pearl-400">{t`Details`}</th>
    );
  return (
    <td className="px-3 py-2 align-top">
      <details>
        <summary className="min-h-[44px] cursor-pointer py-2 text-crimson-300">{t`Details`}</summary>
        <dl className="space-y-2 text-xs">
          {Children.map(children, (cell, i) => (
            <div>
              <dt className="text-pearl-400">{labels[i]}</dt>
              <dd className="break-all text-pearl-100">{cell.props.children}</dd>
            </div>
          ))}
        </dl>
      </details>
    </td>
  );
}

// The local layers cover each edge shadow at the corresponding scroll limit.
export function AdminTableFrame({
  children,
  className,
}: {
  children: ReactNode;
  className: string;
}) {
  return (
    <div
      className={className}
      tabIndex={0}
      style={{
        background:
          'linear-gradient(90deg,#09090b,transparent) left/24px 100% local, linear-gradient(270deg,#09090b,transparent) right/24px 100% local, linear-gradient(90deg,#ffffff26,transparent) left/10px 100%, linear-gradient(270deg,#ffffff26,transparent) right/10px 100%',
        backgroundRepeat: 'no-repeat',
        overflowWrap: 'anywhere',
      }}
    >
      {children}
    </div>
  );
}
