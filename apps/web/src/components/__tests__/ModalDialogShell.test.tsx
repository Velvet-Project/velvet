import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import ModalDialogShell from '../ModalDialogShell';

describe('ModalDialogShell backdrop dismissal', () => {
  it.each([
    { name: 'not opted in', closeOnBackdropClick: undefined, closeDisabled: false },
    { name: 'closing is disabled', closeOnBackdropClick: true, closeDisabled: true },
  ])('does not dismiss when $name', ({ closeOnBackdropClick, closeDisabled }) => {
    const onClose = vi.fn();
    render(
      <ModalDialogShell
        isOpen
        title="Editor"
        closeLabel="Close editor"
        closeOnBackdropClick={closeOnBackdropClick}
        closeDisabled={closeDisabled}
        onClose={onClose}
      >
        <p>Editor content</p>
      </ModalDialogShell>
    );

    const backdrop = screen.getByRole('dialog').parentElement!;
    fireEvent.pointerDown(backdrop);
    fireEvent.pointerUp(backdrop);
    fireEvent.click(backdrop);

    expect(onClose).not.toHaveBeenCalled();
  });
});

describe('ModalDialogShell Escape while closing is disabled', () => {
  const renderShell = (closeDisabled: boolean, onClose: () => void) => (
    <ModalDialogShell
      isOpen
      title="Install plugins"
      closeLabel="Close setup"
      closeDisabled={closeDisabled}
      onClose={onClose}
    >
      <button type="button">Install</button>
      <button type="button">Skip</button>
    </ModalDialogShell>
  );

  it('ignores Escape while disabled, keeps the trap, and closes once re-enabled', () => {
    const onClose = vi.fn();
    const { rerender } = render(renderShell(true, onClose));

    const dialog = screen.getByRole('dialog');
    const skip = screen.getByRole('button', { name: 'Skip' });
    skip.focus();
    fireEvent.keyDown(skip, { key: 'Escape' });
    expect(onClose).not.toHaveBeenCalled();
    expect(dialog).toBeInTheDocument();

    // Focus stays trapped: Tab from the last control wraps to the first enabled one.
    fireEvent.keyDown(skip, { key: 'Tab' });
    expect(screen.getByRole('button', { name: 'Install' })).toHaveFocus();

    rerender(renderShell(false, onClose));
    fireEvent.keyDown(screen.getByRole('button', { name: 'Install' }), { key: 'Escape' });
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it('returns focus to the opener when it closes', () => {
    const opener = document.createElement('button');
    opener.textContent = 'Open';
    document.body.appendChild(opener);
    opener.focus();

    const { rerender } = render(renderShell(false, vi.fn()));
    rerender(
      <ModalDialogShell isOpen={false} title="Install plugins" closeLabel="Close" onClose={vi.fn()}>
        <button type="button">Install</button>
      </ModalDialogShell>
    );

    expect(opener).toHaveFocus();
    opener.remove();
  });
});

it('uses the native top layer and honors the disabled close policy', () => {
  const prototype = HTMLDialogElement.prototype;
  const original = Object.getOwnPropertyDescriptors(prototype);
  const close = vi.fn();
  Object.assign(prototype, {
    showModal() {
      this.open = true;
    },
    close,
  });
  try {
    const onClose = vi.fn();
    const modal = (disabled: boolean) => (
      <ModalDialogShell
        native
        isOpen
        title="Save"
        closeLabel="Close"
        closeDisabled={disabled}
        onClose={onClose}
      >
        <p>Save</p>
      </ModalDialogShell>
    );
    const view = render(modal(true));
    const dialog = screen.getByRole('dialog', { name: 'Save' });
    expect(dialog).toHaveAttribute('open');
    fireEvent(dialog, new Event('cancel', { cancelable: true }));
    expect(onClose).not.toHaveBeenCalled();
    view.rerender(modal(false));
    fireEvent(dialog, new Event('cancel', { cancelable: true }));
    expect(onClose).toHaveBeenCalledTimes(1);
    view.unmount();
    expect(close).toHaveBeenCalled();
  } finally {
    for (const name of ['showModal', 'close'] as const) {
      if (original[name]) Object.defineProperty(prototype, name, original[name]);
      else Reflect.deleteProperty(prototype, name);
    }
  }
});
