/** @type {import('tailwindcss').Config} */
export default {
  // These are HTML tags, prose, event names and language keywords in the source, never utility classes.
  blocklist: [
    'blur', 'collapse', 'container', 'filter', 'grow', 'invisible', 'lowercase',
    'outline', 'resize', 'ring', 'shadow', 'static', 'table', 'visible',
  ],
  // Colors use slash modifiers for alpha. Skip unused standalone opacity utilities and variables.
  corePlugins: {
    backgroundOpacity: false,
    textOpacity: false,
    borderOpacity: false,
    divideOpacity: false,
    placeholderOpacity: false,
    ringOpacity: false,
  },
  content: [
    "./index.html",
    "./src/**/*.{js,ts,jsx,tsx}",
    "!./src/**/__tests__/**",
    "!./src/**/*.test.{js,ts,jsx,tsx}",
    "!./src/locales/**",
    "!./src/{test,server,config}/**",
    "!./src/platform/velvet/generated/**",
  ],
  theme: {
    // Add custom breakpoints including xs for small phones
    screens: {
      'xs': '375px',  // Small phones
      'sm': '640px',  // Default Tailwind
      'md': '768px',  // Default Tailwind
      'lg': '1024px', // Default Tailwind
      'xl': '1280px', // Default Tailwind
      '2xl': '1536px', // Default Tailwind
    },
    extend: {
      // Native-first typography keeps the interface fast and platform familiar.
      fontFamily: {
        'display': ['-apple-system', 'BlinkMacSystemFont', 'SF Pro Display', 'Segoe UI', 'system-ui', 'sans-serif'],
        'body': ['-apple-system', 'BlinkMacSystemFont', 'SF Pro Text', 'Segoe UI', 'system-ui', 'sans-serif'],
        'mono': ['ui-monospace', 'SFMono-Regular', 'Menlo', 'Monaco', 'Consolas', 'monospace'],
      },
      // 4px-based spacing scale (design principles)
      spacing: {
        '0.5': '2px',
        '1': '4px',
        '1.5': '6px',
        '2': '8px',
        '2.5': '10px',
        '3': '12px',
        '4': '16px',
        '5': '20px',
        '6': '24px',
        '8': '32px',
        '10': '40px',
        '12': '48px',
      },
      // Refined color palette - OLED noir with neutral metal accents
      colors: {
        // Background layers
        'noir': {
          950: '#050505', // Deepest black
          900: '#0a0a0b', // Primary background
          850: '#121214', // Elevated surface
          800: '#1b1b1f', // Card background
          700: '#2b2b31', // Borders, dividers
          600: '#3f3f46', // Muted elements
          500: '#5a5a63', // Disabled state
        },
        // Accent - restrained velvet plum
        'crimson': {
          50: '#f5effa',
          100: '#e8d9f4',
          200: '#d3b7e9',
          300: '#ba90da',
          400: '#a06fc0',
          500: '#8754a8',
          600: '#6f3f8f', // Primary accent
          700: '#572f72',
          800: '#422456',
          900: '#2f193d',
          950: '#180d22',
        },
        // Text colors - 4-level contrast hierarchy
        'pearl': {
          50: '#fbfbfa',   // Foreground (primary)
          100: '#f2f0ec',  // Secondary
          200: '#e7e3dc',
          300: '#ccc6bb',
          400: '#aaa49a',  // Muted
          500: '#8a857b',  // Faint text; >= 4.5:1 on noir-800 and darker
          600: '#6e6a61',  // Icons, separators, borders, disabled; >= 3:1 on noir-800 and darker. Not for text.
        },
      },
      // Animation timings (design principles: 150ms micro, 200-250ms larger)
      animation: {
        'fade-in': 'fadeIn 150ms ease-out forwards',
        'fade-in-up': 'fadeInUp 200ms ease-out forwards',
        'fade-in-down': 'fadeInDown 200ms ease-out forwards',
        'scale-in': 'scaleIn 150ms ease-out forwards',
        'slide-in-right': 'slideInRight 200ms ease-out forwards',
        'slide-in-left': 'slideInLeft 200ms ease-out forwards',
        'pulse-soft': 'pulseSoft 2s ease-in-out infinite',
        'shimmer': 'shimmer 1.5s linear infinite',
      },
      keyframes: {
        fadeIn: {
          '0%': { opacity: '0' },
          '100%': { opacity: '1' },
        },
        fadeInUp: {
          '0%': { opacity: '0', transform: 'translateY(8px)' },
          '100%': { opacity: '1', transform: 'translateY(0)' },
        },
        fadeInDown: {
          '0%': { opacity: '0', transform: 'translateY(-8px)' },
          '100%': { opacity: '1', transform: 'translateY(0)' },
        },
        scaleIn: {
          '0%': { opacity: '0', transform: 'scale(0.98)' },
          '100%': { opacity: '1', transform: 'scale(1)' },
        },
        slideInRight: {
          '0%': { opacity: '0', transform: 'translateX(8px)' },
          '100%': { opacity: '1', transform: 'translateX(0)' },
        },
        slideInLeft: {
          '0%': { opacity: '0', transform: 'translateX(-8px)' },
          '100%': { opacity: '1', transform: 'translateX(0)' },
        },
        pulseSoft: {
          '0%, 100%': { opacity: '1' },
          '50%': { opacity: '0.7' },
        },
        shimmer: {
          '0%': { backgroundPosition: '-200% 0' },
          '100%': { backgroundPosition: '200% 0' },
        },
      },
      // Shadows - borders-only approach for dark mode (design principles)
      boxShadow: {
        // Subtle single shadow (dark mode - borders do most of the work)
        'card': '0 1px 3px rgba(0, 0, 0, 0.4)',
        'card-hover': '0 2px 6px rgba(0, 0, 0, 0.5)',
        'dropdown': '0 4px 12px rgba(0, 0, 0, 0.6)',
      },
      // Transitions - design principles easing
      transitionTimingFunction: {
        'smooth': 'cubic-bezier(0.25, 1, 0.5, 1)', // Design principles easing
        'out-expo': 'cubic-bezier(0.19, 1, 0.22, 1)',
      },
      // Backdrop blur
      backdropBlur: {
        'xs': '2px',
      },
      // Border radius - 4px grid (design principles: 4, 6, 8, 12px)
      borderRadius: {
        'sm': '4px',
        'DEFAULT': '6px',
        'md': '8px',
        'lg': '12px',
        'xl': '12px',
        '2xl': '12px',
      },
    },
  },
  plugins: [
    // These variants follow the app policy, including a viewer's override of the OS.
    ({ addVariant }) => {
      addVariant('motion-allowed', ":where(:root[data-motion='allow']) &")
      addVariant('motion-reduced', ":where(:root[data-motion='reduce']) &")
    },
  ],
}
