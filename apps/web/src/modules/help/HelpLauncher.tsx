import React, { useState } from 'react';
import { QuestionMarkCircleIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { configService } from '../../config/runtime';

interface HelpLauncherProps {
  className?: string;
}

const defaultClassName =
  'flex min-h-[44px] min-w-[44px] items-center justify-center p-2 text-pearl-400 transition-colors duration-150 hover:text-pearl-100 disabled:cursor-wait disabled:opacity-60';

const HelpLauncher: React.FC<HelpLauncherProps> = ({ className = defaultClassName }) => {
  const [isStarting, setIsStarting] = useState(false);
  const isHelpEnabled = configService.getConfigSync().VITE_ENABLE_HELP;

  if (!isHelpEnabled) {
    return null;
  }

  const handleClick = async () => {
    if (isStarting) {
      return;
    }

    setIsStarting(true);

    try {
      // Most visits never start the tour, so its code loads with the click.
      const { startHelpTour } = await import('./helpTour');
      await startHelpTour({ enabled: true });
    } catch (error) {
      console.warn('Failed to start help tour:', error);
    } finally {
      setIsStarting(false);
    }
  };

  return (
    <button
      type="button"
      data-help-tour="help"
      onClick={handleClick}
      disabled={isStarting}
      className={className}
      aria-label={t`Start help tour`}
      title={t`Start help tour`}
    >
      <QuestionMarkCircleIcon className="h-5 w-5" />
    </button>
  );
};

export default HelpLauncher;
