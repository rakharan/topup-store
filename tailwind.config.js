/** @type {import('tailwindcss').Config} */
module.exports = {
  darkMode: 'class',
  content: [
    './web/templates/**/*.html',
  ],
  theme: {
    extend: {
      colors: {
        primary: '#22D3EE',
        accent: '#FACC15',
        sunny: '#FACC15',
        dark: '#0F2340',
        darker: '#0B1A30',
      },
      fontFamily: {
        sans: ['Nunito', 'ui-sans-system', 'system-ui', 'sans-serif'],
        display: ['"Baloo 2"', 'Nunito', 'sans-serif'],
      },
      animation: {
        'pulse-slow': 'pulse 3s cubic-bezier(0.4, 0, 0.6, 1) infinite',
        'fade-in': 'fadeIn 0.5s ease-out',
      },
      keyframes: {
        fadeIn: {
          '0%': { opacity: '0', transform: 'translateY(10px)' },
          '100%': { opacity: '1', transform: 'translateY(0)' },
        }
      }
    }
  },
  plugins: [],
}
