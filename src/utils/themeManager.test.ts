import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  THEME_STORAGE_KEY,
  ACCENT_STORAGE_KEY,
  getSystemTheme,
  getStoredTheme,
  setStoredTheme,
  resolveTheme,
  toggleTheme,
  applyThemeToDocument,
  getThemeLabel,
  getThemeIcon,
  watchSystemTheme,
  getStoredAccentColor,
  setStoredAccentColor,
  applyAccentColorToDocument,
  type ThemeChoice,
  type ResolvedTheme,
} from './themeManager.ts';

describe('themeManager', () => {
  describe('getSystemTheme', () => {
    it('reads the dark color-scheme media query from matchMedia', () => {
      const originalWindow = (globalThis as any).window;
      try {
        let queried: string | undefined;
        (globalThis as any).window = {
          matchMedia: (query: string) => {
            queried = query;
            return { matches: true };
          },
        };
        assert.equal(getSystemTheme(), true);
        assert.equal(queried, '(prefers-color-scheme: dark)');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns false when the system prefers light', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: () => ({ matches: false }),
        };
        assert.equal(getSystemTheme(), false);
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('defaults to dark when matchMedia throws', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: () => {
            throw new Error('matchMedia blocked');
          },
        };
        assert.equal(getSystemTheme(), true);
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('defaults to dark when matchMedia is unavailable', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {};
        assert.equal(getSystemTheme(), true);
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });
  });

  describe('getStoredTheme', () => {
    it('defaults to system when localStorage is empty', () => {
      const mockStorage = {
        getItem: (_key: string) => null,
      };
      assert.equal(getStoredTheme(mockStorage), 'system');
    });

    it('returns system when stored value is system', () => {
      const mockStorage = {
        getItem: (key: string) => (key === THEME_STORAGE_KEY ? 'system' : null),
      };
      assert.equal(getStoredTheme(mockStorage), 'system');
    });

    it('returns macchiato when stored value is macchiato', () => {
      const mockStorage = {
        getItem: (key: string) => (key === THEME_STORAGE_KEY ? 'macchiato' : null),
      };
      assert.equal(getStoredTheme(mockStorage), 'macchiato');
    });

    it('returns latte when stored value is latte', () => {
      const mockStorage = {
        getItem: (key: string) => (key === THEME_STORAGE_KEY ? 'latte' : null),
      };
      assert.equal(getStoredTheme(mockStorage), 'latte');
    });

    it('returns macchiato for legacy dark stored value', () => {
      const mockStorage = {
        getItem: (key: string) => (key === THEME_STORAGE_KEY ? 'dark' : null),
      };
      assert.equal(getStoredTheme(mockStorage), 'macchiato');
    });

    it('returns system for unknown stored theme string', () => {
      const mockStorage = {
        getItem: () => 'unknown-theme',
      };
      assert.equal(getStoredTheme(mockStorage), 'system');
    });

    it('returns system when storage is undefined', () => {
      assert.equal(getStoredTheme({} as any), 'system');
    });

    it('returns system when storage read throws', () => {
      const mockStorage = {
        getItem: () => {
          throw new Error('storage blocked');
        },
      };
      assert.equal(getStoredTheme(mockStorage), 'system');
    });

    it('falls back to the legacy theme storage key', () => {
      const mockStorage = {
        getItem: (key: string) => (key === 'prox_orch_theme' ? 'latte' : null),
      };
      assert.equal(getStoredTheme(mockStorage), 'latte');
    });

    it('reads the global window localStorage when no storage is given', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          localStorage: {
            getItem: (key: string) => (key === THEME_STORAGE_KEY ? 'macchiato' : null),
          },
        };
        assert.equal(getStoredTheme(), 'macchiato');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns system when the global localStorage getter throws', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          get localStorage() {
            throw new Error('storage blocked');
          },
        };
        assert.equal(getStoredTheme(), 'system');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });
  });

  describe('setStoredTheme', () => {
    it('persists selected theme choice to storage key', () => {
      let storedKey = '';
      let storedValue = '';
      const mockStorage = {
        setItem: (key: string, value: string) => {
          storedKey = key;
          storedValue = value;
        },
      };

      setStoredTheme('system', mockStorage);
      assert.equal(storedKey, THEME_STORAGE_KEY);
      assert.equal(storedValue, 'system');

      setStoredTheme('macchiato', mockStorage);
      assert.equal(storedValue, 'macchiato');

      setStoredTheme('latte', mockStorage);
      assert.equal(storedValue, 'latte');
    });

    it('handles storage errors gracefully without throwing', () => {
      const mockStorage = {
        setItem: () => {
          throw new Error('QuotaExceeded');
        },
      };
      assert.doesNotThrow(() => {
        setStoredTheme('macchiato', mockStorage);
      });
    });

    it('persists through the global window localStorage when no storage is given', () => {
      const originalWindow = (globalThis as any).window;
      try {
        const saved: Record<string, string> = {};
        (globalThis as any).window = {
          localStorage: {
            setItem: (key: string, value: string) => {
              saved[key] = value;
            },
          },
        };
        setStoredTheme('latte');
        assert.equal(saved[THEME_STORAGE_KEY], 'latte');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });
  });

  describe('resolveTheme', () => {
    it('resolves system to macchiato when system preference is dark', () => {
      assert.equal(resolveTheme('system', true), 'macchiato');
    });

    it('resolves system to latte when system preference is light', () => {
      assert.equal(resolveTheme('system', false), 'latte');
    });

    it('resolves macchiato to macchiato regardless of system preference', () => {
      assert.equal(resolveTheme('macchiato', false), 'macchiato');
      assert.equal(resolveTheme('macchiato', true), 'macchiato');
    });

    it('resolves latte to latte regardless of system preference', () => {
      assert.equal(resolveTheme('latte', false), 'latte');
      assert.equal(resolveTheme('latte', true), 'latte');
    });

    it('resolves legacy dark to macchiato', () => {
      assert.equal(resolveTheme('dark', false), 'macchiato');
      assert.equal(resolveTheme('dark', true), 'macchiato');
    });

    it('resolves unknown or empty choice using system preference', () => {
      assert.equal(resolveTheme(undefined as any, true), 'macchiato');
      assert.equal(resolveTheme(null as any, false), 'latte');
      assert.equal(resolveTheme('custom' as any, true), 'macchiato');
      assert.equal(resolveTheme('custom' as any, false), 'latte');
    });
  });

  describe('toggleTheme', () => {
    it('cycles system -> macchiato -> latte -> system', () => {
      assert.equal(toggleTheme('system'), 'macchiato');
      assert.equal(toggleTheme('macchiato'), 'latte');
      assert.equal(toggleTheme('latte'), 'system');
    });

    it('handles legacy dark by toggling to latte', () => {
      assert.equal(toggleTheme('dark' as any), 'latte');
    });
  });

  describe('applyThemeToDocument', () => {
    it('sets data-theme="macchiato" and manages classes for macchiato', () => {
      const attributes: Record<string, string> = {};
      const classes = new Set<string>();

      const mockElement = {
        setAttribute: (name: string, value: string) => {
          attributes[name] = value;
        },
        classList: {
          add: (...tokens: string[]) => {
            tokens.forEach((c) => classes.add(c));
          },
          remove: (...tokens: string[]) => {
            tokens.forEach((c) => classes.delete(c));
          },
        },
      };

      const resolved = applyThemeToDocument('macchiato', mockElement);
      assert.equal(resolved, 'macchiato');
      assert.equal(attributes['data-theme'], 'macchiato');
      assert.equal(attributes['data-theme-choice'], 'macchiato');
      assert.equal(classes.has('theme-macchiato'), true);
      assert.equal(classes.has('theme-latte'), false);
    });

    it('sets data-theme="latte" and manages classes for latte', () => {
      const attributes: Record<string, string> = {};
      const classes = new Set<string>(['theme-macchiato']);

      const mockElement = {
        setAttribute: (name: string, value: string) => {
          attributes[name] = value;
        },
        classList: {
          add: (...tokens: string[]) => {
            tokens.forEach((c) => classes.add(c));
          },
          remove: (...tokens: string[]) => {
            tokens.forEach((c) => classes.delete(c));
          },
        },
      };

      const resolved = applyThemeToDocument('latte', mockElement);
      assert.equal(resolved, 'latte');
      assert.equal(attributes['data-theme'], 'latte');
      assert.equal(attributes['data-theme-choice'], 'latte');
      assert.equal(classes.has('theme-latte'), true);
      assert.equal(classes.has('theme-macchiato'), false);
    });

    it('resolves system choice using systemIsDark parameter', () => {
      const attributes: Record<string, string> = {};
      const classes = new Set<string>();

      const mockElement = {
        setAttribute: (name: string, value: string) => {
          attributes[name] = value;
        },
        classList: {
          add: (...tokens: string[]) => {
            tokens.forEach((c) => classes.add(c));
          },
          remove: (...tokens: string[]) => {
            tokens.forEach((c) => classes.delete(c));
          },
        },
      };

      const resolvedDark = applyThemeToDocument('system', mockElement, true);
      assert.equal(resolvedDark, 'macchiato');
      assert.equal(attributes['data-theme'], 'macchiato');
      assert.equal(attributes['data-theme-choice'], 'system');
      assert.equal(classes.has('theme-macchiato'), true);

      const resolvedLight = applyThemeToDocument('system', mockElement, false);
      assert.equal(resolvedLight, 'latte');
      assert.equal(attributes['data-theme'], 'latte');
      assert.equal(attributes['data-theme-choice'], 'system');
      assert.equal(classes.has('theme-latte'), true);
    });

    it('falls back to getSystemTheme when systemIsDark is omitted', () => {
      const originalWindow = (globalThis as any).window;
      try {
        const attributes: Record<string, string> = {};
        const mockElement = {
          setAttribute: (name: string, value: string) => {
            attributes[name] = value;
          },
        };

        (globalThis as any).window = { matchMedia: () => ({ matches: true }) };
        assert.equal(applyThemeToDocument('system', mockElement), 'macchiato');
        assert.equal(attributes['data-theme'], 'macchiato');

        (globalThis as any).window = { matchMedia: () => ({ matches: false }) };
        assert.equal(applyThemeToDocument('system', mockElement), 'latte');
        assert.equal(attributes['data-theme'], 'latte');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns the resolved theme when there is no target element or document', () => {
      const originalDocument = (globalThis as any).document;
      try {
        (globalThis as any).document = undefined;
        assert.equal(applyThemeToDocument('latte'), 'latte');
        assert.equal(applyThemeToDocument('system', undefined, false), 'latte');
      } finally {
        (globalThis as any).document = originalDocument;
      }
    });
  });

  describe('getThemeLabel & getThemeIcon', () => {
    it('returns appropriate label and icon for system mode', () => {
      assert.equal(getThemeLabel('system'), 'Theme: System');
      assert.equal(getThemeIcon('system'), 'desktop_windows');
    });

    it('returns appropriate label and icon for macchiato mode', () => {
      assert.equal(getThemeLabel('macchiato'), 'Theme: Macchiato');
      assert.equal(getThemeIcon('macchiato'), 'dark_mode');
    });

    it('returns appropriate label and icon for latte mode', () => {
      assert.equal(getThemeLabel('latte'), 'Theme: Latte');
      assert.equal(getThemeIcon('latte'), 'light_mode');
    });

    it('handles legacy dark gracefully', () => {
      assert.equal(getThemeLabel('dark' as any), 'Theme: Dark');
      assert.equal(getThemeIcon('dark' as any), 'dark_mode');
    });

    it('includes the resolved flavour in the system label when provided', () => {
      assert.equal(getThemeLabel('system', 'macchiato'), 'Theme: System (Dark)');
      assert.equal(getThemeLabel('system', 'latte'), 'Theme: System (Light)');
    });

    it('falls back to the system label for an unknown theme', () => {
      assert.equal(getThemeLabel('custom' as any), 'Theme: System');
    });
  });

  describe('watchSystemTheme', () => {
    it('returns a no-op cleanup when matchMedia is unavailable', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = undefined;
        const cleanup = watchSystemTheme(() => {});
        assert.equal(typeof cleanup, 'function');
        assert.doesNotThrow(() => cleanup());
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('registers media query listener and invokes callback on change', () => {
      let listener: ((e: { matches: boolean }) => void) | null = null;
      let removed = false;

      const mockMediaQueryList = {
        matches: true,
        addEventListener: (event: string, cb: any) => {
          if (event === 'change') listener = cb;
        },
        removeEventListener: (event: string, cb: any) => {
          if (event === 'change' && cb === listener) removed = true;
        },
      };

      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: (query: string) => {
            assert.equal(query, '(prefers-color-scheme: dark)');
            return mockMediaQueryList;
          },
        };

        let detectedIsDark = false;
        const cleanup = watchSystemTheme((isDark) => {
          detectedIsDark = isDark;
        });

        assert.equal(typeof listener, 'function');
        // Simulate OS theme switch to light
        listener!({ matches: false });
        assert.equal(detectedIsDark, false);

        // Simulate OS theme switch to dark
        listener!({ matches: true });
        assert.equal(detectedIsDark, true);

        // Cleanup
        cleanup();
        assert.equal(removed, true);
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('supports the legacy addListener/removeListener media query API', () => {
      let listener: ((e: { matches: boolean }) => void) | null = null;
      let removed = false;

      const mockMediaQueryList = {
        matches: false,
        addListener: (cb: any) => {
          listener = cb;
        },
        removeListener: (cb: any) => {
          if (cb === listener) removed = true;
        },
      };

      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: (query: string) => {
            assert.equal(query, '(prefers-color-scheme: dark)');
            return mockMediaQueryList;
          },
        };

        let detectedIsDark = true;
        const cleanup = watchSystemTheme((isDark) => {
          detectedIsDark = isDark;
        });

        assert.equal(typeof listener, 'function');
        listener!({ matches: false });
        assert.equal(detectedIsDark, false);
        listener!({ matches: true });
        assert.equal(detectedIsDark, true);

        cleanup();
        assert.equal(removed, true);
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns a no-op cleanup when matchMedia throws', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: () => {
            throw new Error('matchMedia blocked');
          },
        };
        const cleanup = watchSystemTheme(() => {});
        assert.equal(typeof cleanup, 'function');
        assert.doesNotThrow(() => cleanup());
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns a no-op cleanup when the media query has no listener API', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          matchMedia: () => ({ matches: true }),
        };
        const cleanup = watchSystemTheme(() => {});
        assert.equal(typeof cleanup, 'function');
        assert.doesNotThrow(() => cleanup());
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });
  });

  describe('Accent Colors', () => {
    it('defaults to blue when storage is empty', () => {
      const mockStorage = {
        getItem: () => null,
        setItem: () => {},
      };
      assert.equal(getStoredAccentColor(mockStorage), 'blue');
    });

    it('persists and retrieves accent color', () => {
      let saved = '';
      const mockStorage = {
        getItem: () => saved,
        setItem: (_k: string, v: string) => {
          saved = v;
        },
      };
      setStoredAccentColor('teal', mockStorage);
      assert.equal(saved, 'teal');
      assert.equal(getStoredAccentColor(mockStorage), 'teal');
    });

    it('applies accent data attribute to document element', () => {
      const attributes: Record<string, string> = {};
      const mockElement = {
        setAttribute: (name: string, value: string) => {
          attributes[name] = value;
        },
      };
      applyAccentColorToDocument('peach', mockElement);
      assert.equal(attributes['data-accent'], 'peach');
    });

    it('returns blue when storage read throws', () => {
      const mockStorage = {
        getItem: () => {
          throw new Error('storage blocked');
        },
      };
      assert.equal(getStoredAccentColor(mockStorage), 'blue');
    });

    it('returns blue for an invalid stored accent color', () => {
      const mockStorage = {
        getItem: () => 'not-a-color',
      };
      assert.equal(getStoredAccentColor(mockStorage), 'blue');
    });

    it('falls back to the legacy accent storage key', () => {
      const mockStorage = {
        getItem: (key: string) => (key === 'prox_orch_accent_color' ? 'mauve' : null),
      };
      assert.equal(getStoredAccentColor(mockStorage), 'mauve');
    });

    it('reads the global window localStorage when no storage is given', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = {
          localStorage: {
            getItem: (key: string) => (key === ACCENT_STORAGE_KEY ? 'teal' : null),
          },
        };
        assert.equal(getStoredAccentColor(), 'teal');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('does not throw when storage write fails', () => {
      const mockStorage = {
        setItem: () => {
          throw new Error('QuotaExceeded');
        },
      };
      assert.doesNotThrow(() => setStoredAccentColor('green', mockStorage));
    });

    it('persists through the global window localStorage when no storage is given', () => {
      const originalWindow = (globalThis as any).window;
      try {
        const saved: Record<string, string> = {};
        (globalThis as any).window = {
          localStorage: {
            setItem: (key: string, value: string) => {
              saved[key] = value;
            },
          },
        };
        setStoredAccentColor('blue');
        assert.equal(saved[ACCENT_STORAGE_KEY], 'blue');
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('is a no-op when window is undefined', () => {
      const originalWindow = (globalThis as any).window;
      try {
        (globalThis as any).window = undefined;
        assert.doesNotThrow(() => setStoredAccentColor('blue'));
      } finally {
        (globalThis as any).window = originalWindow;
      }
    });

    it('returns silently when there is no target element or document', () => {
      const originalDocument = (globalThis as any).document;
      try {
        (globalThis as any).document = undefined;
        assert.doesNotThrow(() => applyAccentColorToDocument('blue'));
      } finally {
        (globalThis as any).document = originalDocument;
      }
    });

    it('applies the accent to the global document element when no target is given', () => {
      const originalDocument = (globalThis as any).document;
      try {
        const attributes: Record<string, string> = {};
        (globalThis as any).document = {
          documentElement: {
            setAttribute: (name: string, value: string) => {
              attributes[name] = value;
            },
          },
        };
        applyAccentColorToDocument('teal');
        assert.equal(attributes['data-accent'], 'teal');
      } finally {
        (globalThis as any).document = originalDocument;
      }
    });
  });
});
