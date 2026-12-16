import React, { useId } from 'react';

import {
  getSettingsSectionLabel,
  settingsSectionElementId,
  settingsSectionHeadingId,
} from './settingsSections';
import type { SettingsSectionId } from './settingsSections';

/** A top-level Settings section: the jump target for `/settings#<id>`. */
export const SettingsSection: React.FC<{ id: SettingsSectionId; children: React.ReactNode }> = ({
  id,
  children,
}) => (
  <section
    id={settingsSectionElementId(id)}
    aria-labelledby={settingsSectionHeadingId(id)}
    className="scroll-mt-20 space-y-3 lg:scroll-mt-4"
  >
    <h2
      id={settingsSectionHeadingId(id)}
      tabIndex={-1}
      className="px-1 font-display text-lg font-semibold tracking-tight text-pearl-50 focus:outline-none"
    >
      {getSettingsSectionLabel(id)}
    </h2>
    {children}
  </section>
);

/** The surface every group of rows sits on. Rows inside are separated by a divider. */
export const SettingsCard: React.FC<{ children: React.ReactNode; className?: string }> = ({
  children,
  className = '',
}) => (
  <div
    className={`divide-y divide-noir-700 rounded-lg border border-noir-700 bg-noir-850 px-4 ${className}`}
  >
    {children}
  </div>
);

/** One setting inside a card. */
export const SettingsRow: React.FC<{ children: React.ReactNode; className?: string }> = ({
  children,
  className = '',
}) => <div className={`py-4 ${className}`}>{children}</div>;

/** The heading for a titled group inside a section, such as Haptic devices. */
export const settingsGroupHeadingClass = 'px-1 text-sm font-medium text-pearl-300';

interface SettingsSwitchProps {
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  'aria-label'?: string;
  'aria-labelledby'?: string;
  'aria-describedby'?: string;
}

/** The on/off switch used by every Settings toggle. Changes apply as soon as it is pressed. */
export const SettingsSwitch: React.FC<SettingsSwitchProps> = ({
  checked,
  onChange,
  disabled,
  ...aria
}) => (
  <button
    type="button"
    role="switch"
    aria-checked={checked}
    disabled={disabled}
    onClick={() => onChange(!checked)}
    className={`relative inline-flex h-7 w-12 flex-shrink-0 items-center rounded-full transition-all duration-200 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-crimson-400 disabled:opacity-60 ${
      checked ? 'bg-crimson-600' : 'bg-noir-600'
    }`}
    {...aria}
  >
    <span
      className={`inline-block h-4 w-4 transform rounded-full bg-pearl-50 transition-transform duration-200 ${
        checked ? 'translate-x-6 rtl:-translate-x-6' : 'translate-x-1 rtl:-translate-x-1'
      }`}
    />
  </button>
);

interface SettingsSwitchRowProps {
  label: string;
  description: React.ReactNode;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  /** The switch's accessible name; defaults to the visible label. */
  switchLabel?: string;
  /** Shown under the row, inside the same divider (e.g. a PIN prompt the switch opens). */
  children?: React.ReactNode;
}

/** A label, its help text and a switch on one row. */
export const SettingsSwitchRow: React.FC<SettingsSwitchRowProps> = ({
  label,
  description,
  checked,
  onChange,
  disabled,
  switchLabel,
  children,
}) => {
  const id = useId();
  return (
    <SettingsRow className="space-y-3">
      <div className="flex min-h-[44px] items-center justify-between gap-4">
        <div>
          <p id={`${id}-label`} className="text-sm text-pearl-200">
            {label}
          </p>
          <div id={`${id}-help`} className="mt-0.5 space-y-1 text-xs text-pearl-500">
            {description}
          </div>
        </div>
        <SettingsSwitch
          checked={checked}
          onChange={onChange}
          disabled={disabled}
          aria-label={switchLabel ?? label}
          aria-describedby={`${id}-help`}
        />
      </div>
      {children}
    </SettingsRow>
  );
};

export interface SettingsChoice<T extends string> {
  value: T;
  label: string;
  title?: string;
}

interface SettingsChoiceGroupProps<T extends string> {
  label: string;
  description: string;
  options: Array<SettingsChoice<T>>;
  value: T;
  onChange: (value: T) => void;
  /** Grid columns for the buttons, e.g. `grid-cols-3`. */
  columnsClassName?: string;
}

/**
 * A labeled set of mutually exclusive buttons (content type, thumbnail size, player). The
 * pressed button is the current value; pressing another applies it at once.
 */
export const SettingsChoiceGroup = <T extends string>({
  label,
  description,
  options,
  value,
  onChange,
  columnsClassName = 'grid-cols-2',
}: SettingsChoiceGroupProps<T>) => {
  const id = useId();
  return (
    <SettingsRow>
      <div
        role="group"
        aria-labelledby={`${id}-label`}
        aria-describedby={`${id}-help`}
        className="space-y-2"
      >
        <p id={`${id}-label`} className="text-sm text-pearl-200">
          {label}
        </p>
        <p id={`${id}-help`} className="text-xs text-pearl-500">
          {description}
        </p>
        <div className={`grid gap-2 pt-1 ${columnsClassName}`}>
          {options.map((option) => (
            <button
              key={option.value}
              type="button"
              title={option.title}
              aria-pressed={value === option.value}
              onClick={() => onChange(option.value)}
              className={`min-h-[44px] rounded-lg px-3 py-2.5 text-sm transition-all duration-200 focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-crimson-400 ${
                value === option.value
                  ? 'bg-crimson-600 text-pearl-50'
                  : 'bg-noir-700 text-pearl-300 hover:bg-noir-600'
              }`}
            >
              {option.label}
            </button>
          ))}
        </div>
      </div>
    </SettingsRow>
  );
};
