Feature: Dhira sees the homelab's incidents beside his cards
  The homelab's monitors post signed webhooks to Camelot's receiver; each
  incident is one card on the homelab board, its repeats counted on it.

  Scenario: A signed webhook opens an incident; a repeat counts on the same card
    Given the homelab receives a signed "critical" alert "Fixture NAS is down"
    And the homelab receives a signed "critical" alert "Fixture NAS is down"
    When Dhira opens "/homelab"
    Then the incident "Fixture NAS is down" shows "critical" and "2 reports"
    And he sees "Active alerts by source"

  Scenario: A delivery signed only with the old header is refused and records nothing
    When a "critical" alert "Fixture forged alert" arrives signed only with the old header
    Then the receiver refuses it with 401
    When Dhira opens "/homelab"
    Then he no longer sees "Fixture forged alert"

  Scenario: The updates page says where its rows come from
    Given Dhira opens "/homelab/updates"
    Then he sees the heading "Container updates"
    And he sees "They arrive with camelot homelab import."

  Scenario Outline: The homelab pages are accessible and fit a phone
    Given the homelab receives a signed "warning" alert "Fixture disk almost full"
    And Dhira opens "<path>" on a <width> px wide screen
    Then the page has no horizontal scroll
    And the page has no detectable accessibility violations

    Examples:
      | path             | width |
      | /homelab         | 390   |
      | /homelab         | 1280  |
      | /homelab/updates | 390   |
      | /homelab/updates | 1280  |

  Scenario Outline: The homelab pages are accessible in the dark theme
    Given Dhira's system is set to dark
    And the homelab receives a signed "critical" alert "Fixture router unreachable"
    And Dhira opens "<path>" on a <width> px wide screen
    Then the page has no horizontal scroll
    And the page has no detectable accessibility violations

    Examples:
      | path             | width |
      | /homelab         | 390   |
      | /homelab         | 1280  |
      | /homelab/updates | 1280  |
